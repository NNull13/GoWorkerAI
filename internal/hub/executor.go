package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

// checkAdapter names the agent that runs a project check command.
const checkAdapter = "command"

func (s *Hub) run(parent context.Context, task tasks.Task) {
	ctx, cancel := context.WithCancel(parent)
	s.notify.start(task.ID, cancel)
	defer func() {
		cancel()
		s.notify.clear()
	}()

	revision, err := s.db.Revision(ctx, task.Revision)
	if err != nil {
		s.complete(task, "", executionFailure(err), err)
		return
	}
	cfg, err := s.catalog(revision)
	if err != nil {
		s.complete(task, "", tasks.Failed, err)
		return
	}
	project := cfg.Projects[task.Project]
	workflow := cfg.Workflows[task.Workflow]
	workspace := filepath.Join(s.stateDir, "workspaces", task.ID)
	status, err := s.execute(ctx, task, cfg, project, workflow, workspace)
	if status != tasks.AwaitingApproval {
		s.complete(task, project.Root, status, err)
	}
}

func (s *Hub) execute(ctx context.Context, task tasks.Task, cfg workflows.Catalog, project workflows.Project, workflow workflows.Workflow, workspace string) (tasks.Status, error) {
	if err := s.checkCancellation(ctx, task.ID); err != nil {
		return executionFailure(err), err
	}
	policy, ok := workflows.Authority(cfg, task.Project, task.Workflow)
	if !ok {
		return tasks.Failed, errors.New("task authority is absent from its revision")
	}
	if err := s.requirePolicy(ctx, task, policy); err != nil {
		return executionFailure(err), err
	}
	if err := s.ws.Ensure(ctx, project.Root, workspace); err != nil {
		return executionFailure(err), err
	}
	artifacts := filepath.Join(s.artifactsDir, task.ID)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return tasks.Failed, err
	}
	base, err := s.ws.Base(ctx, workspace, artifacts, task.Step == 0)
	if err != nil {
		return executionFailure(err), err
	}
	evidence, approved, err := s.restore(ctx, task.ID)
	if err != nil {
		return executionFailure(err), err
	}
	if approved != nil {
		if !s.checkSnapshot(ctx, workspace, artifacts, base, approved.Snapshot) || approved.Policy != policy {
			return tasks.Failed, errors.New("approved workspace or authority changed")
		}
	}
	if task.Step < 0 || task.Step > len(workflow.Steps) {
		return tasks.Failed, errors.New("task step is outside its workflow")
	}
	output := attemptOutput{hub: s, task: task}
	defer output.flushUsage(ctx)
	for index, step := range workflow.Steps[task.Step:] {
		if err := s.requirePolicy(ctx, task, policy); err != nil {
			return executionFailure(err), err
		}
		if step.Kind == workflows.StepApproval {
			output.flushUsage(ctx)
			err := s.gate(ctx, task, step, cfg.ApprovalTimeout, workspace, artifacts, base, policy, evidence)
			if err != nil {
				return executionFailure(err), err
			}
			return tasks.AwaitingApproval, nil
		}
		if step.From == nil {
			for prior := task.Step + index - 1; prior >= 0; prior-- {
				id := workflow.Steps[prior].ID
				if _, ok := evidence[id]; ok {
					step.From = []string{id}
					break
				}
			}
		}
		stream := stepOutput{attempt: &output, id: step.ID, index: task.Step + index}
		data, err := s.executeStep(ctx, cfg, project, task, step, workspace, artifacts, base, evidence, &stream)
		if err != nil {
			return executionFailure(err), err
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return tasks.Failed, err
		}
		if err := s.db.Advance(ctx, task.ID, task.AttemptID, payload); err != nil {
			return executionFailure(err), err
		}
		evidence[step.ID] = data
	}
	return tasks.Succeeded, nil
}

func (s *Hub) executeStep(ctx context.Context, cfg workflows.Catalog, project workflows.Project, task tasks.Task, step workflows.Step, workspace, artifacts, base string, prior map[string]workflows.StepEvidence, stream *stepOutput) (workflows.StepEvidence, error) {
	logPath := filepath.Join(artifacts, step.ID+".log")
	agentStep := agents.Step{Workspace: workspace, LogPath: logPath}
	var (
		name string
		opts agents.Options
	)
	switch step.Kind {
	case workflows.StepAgent:
		profile := cfg.Profiles[step.Profile]
		name = profile.Adapter
		opts.Executable = profile.Executable
		agentStep.Model = profile.Model
		agentStep.Access = profile.Access
		agentStep.Network = profile.Network
		agentStep.Timeout = profile.Timeout
		agentStep.Prompt = workflows.Prompt(profile.Instructions, step, task.Inputs, prior)
	case workflows.StepCheck:
		name = checkAdapter
		opts.Argv = project.Check.Argv
		agentStep.Timeout = project.Check.Timeout
	default:
		return workflows.StepEvidence{}, fmt.Errorf("unsupported step type %q", step.Kind)
	}
	agent, err := s.newAgent(name, opts)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	result, err := stream.run(ctx, agent, agentStep)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	if result.ExitCode != 0 {
		return workflows.StepEvidence{}, fmt.Errorf("step %s failed with exit status %d; see %s", step.ID, result.ExitCode, logPath)
	}
	snapshot, report, err := workspaceEvidence(ctx, s.ws, workspace, artifacts, base)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("capture workspace: %w", err)
	}
	reportPath := filepath.Join(artifacts, step.ID+".diff")
	if err := writeArtifact(reportPath, report); err != nil {
		return workflows.StepEvidence{}, err
	}
	return workflows.StepEvidence{
		Step: step.ID, Snapshot: snapshot, Report: reportPath, Log: logPath, Output: result.Output,
	}, nil
}

func (s *Hub) gate(ctx context.Context, task tasks.Task, step workflows.Step, timeout time.Duration, workspace, artifacts, base, policy string, observed map[string]workflows.StepEvidence) error {
	snapshot, _, err := workspaceEvidence(ctx, s.ws, workspace, artifacts, base)
	if err != nil {
		return err
	}
	subject := tasks.Subject[workflows.StepEvidence]{Policy: policy, Snapshot: snapshot}
	for _, id := range step.Of {
		item, ok := observed[id]
		if !ok {
			return fmt.Errorf("approval evidence for step %q is missing", id)
		}
		subject.Evidence = append(subject.Evidence, item)
	}
	if len(subject.Evidence) == 0 || subject.Evidence[len(subject.Evidence)-1].Snapshot != snapshot {
		return errors.New("workspace changed after the last reviewed step; submit a new run")
	}
	value, err := json.Marshal(subject)
	if err != nil {
		return err
	}
	return s.db.PauseApproval(ctx, task.ID, task.AttemptID, hashJSON(subject), value, s.now().Add(timeout))
}

func (s *Hub) restore(ctx context.Context, id string) (map[string]workflows.StepEvidence, *tasks.Subject[workflows.StepEvidence], error) {
	events, err := s.db.Events(ctx, id, tasks.StepCompleted, tasks.ApprovalApproved, tasks.ApprovalSuperseded)
	if err != nil {
		return nil, nil, err
	}
	evidence := make(map[string]workflows.StepEvidence)
	var approved *tasks.Subject[workflows.StepEvidence]
	for _, event := range events {
		switch event.Kind {
		case tasks.StepCompleted:
			var step workflows.StepEvidence
			if err := json.Unmarshal(event.Data, &step); err != nil {
				return nil, nil, err
			}
			evidence[step.Step] = step
			approved = nil
		case tasks.ApprovalApproved:
			var data struct {
				ID string `json:"approval_id"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return nil, nil, err
			}
			row, err := s.db.Approval(ctx, data.ID)
			if err != nil {
				return nil, nil, err
			}
			if row.State == tasks.Approved {
				var subject tasks.Subject[workflows.StepEvidence]
				if err := json.Unmarshal(row.Subject, &subject); err != nil {
					return nil, nil, err
				}
				approved = &subject
			}
		case tasks.ApprovalSuperseded:
			approved = nil
		}
	}
	return evidence, approved, nil
}

func (s *Hub) complete(task tasks.Task, project string, status tasks.Status, cause error) {
	workspace := filepath.Join(s.stateDir, "workspaces", task.ID)
	var delivery tasks.Delivery
	if status == tasks.Succeeded {
		var err error
		delivery, err = s.deliver(task, project, workspace)
		switch {
		case errors.Is(err, workspaces.ErrNoChanges):
			cause = workspaces.ErrNoChanges
		case errors.Is(err, storage.ErrCancelRequested):
			status, cause = tasks.Cancelled, err
		case err != nil:
			status, cause = tasks.Interrupted, fmt.Errorf("deliver: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	if status != tasks.Interrupted && project != "" {
		if err := s.ws.Remove(ctx, project, workspace); err != nil {
			status = tasks.Interrupted
			cause = errors.Join(cause, fmt.Errorf("cleanup workspace: %w", err))
		}
	}
	reason := ""
	if cause != nil {
		reason = cause.Error()
	}
	if err := s.db.Finish(ctx, task.ID, task.AttemptID, status, reason, delivery); err != nil {
		log.Printf("finish task %s: %v", task.ID, err)
	}
}

func (s *Hub) deliver(task tasks.Task, project, workspace string) (tasks.Delivery, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	if err := s.checkCancellation(ctx, task.ID); err != nil {
		return tasks.Delivery{}, err
	}
	artifacts := filepath.Join(s.artifactsDir, task.ID)
	base, err := s.ws.Base(ctx, workspace, artifacts, false)
	if err != nil {
		return tasks.Delivery{}, err
	}
	branch := "goworker/" + task.ID
	commit, err := s.ws.Deliver(ctx, project, workspace, artifacts, base, branch)
	if err != nil {
		return tasks.Delivery{}, err
	}
	return tasks.Delivery{Branch: branch, Commit: commit}, nil
}

func (s *Hub) cleanupTerminal(ctx context.Context) error {
	dir := filepath.Join(s.stateDir, "workspaces")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		task, err := s.db.Get(ctx, entry.Name())
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if task.Status.Terminal() && task.Status != tasks.Interrupted {
			rev, err := s.db.Revision(ctx, task.Revision)
			if err != nil {
				return err
			}
			cfg, err := s.catalog(rev)
			if err != nil {
				return err
			}
			if err := s.ws.Remove(ctx, cfg.Projects[task.Project].Root, filepath.Join(dir, task.ID)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Hub) checkCancellation(ctx context.Context, id string) error {
	task, err := s.db.Get(ctx, id)
	if err != nil {
		return err
	}
	if task.Status == tasks.Cancelling {
		return storage.ErrCancelRequested
	}
	return nil
}

func (s *Hub) requirePolicy(ctx context.Context, task tasks.Task, pinned string) error {
	if err := s.checkCancellation(ctx, task.ID); err != nil {
		return err
	}
	ok, err := s.policyMatches(ctx, task, pinned)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("task authority changed; submit it against the active revision")
	}
	return nil
}

func (s *Hub) policyMatches(ctx context.Context, task tasks.Task, pinned string) (bool, error) {
	cfg, err := s.activeCatalog(ctx)
	if err != nil {
		return false, err
	}
	current, ok := workflows.Authority(cfg, task.Project, task.Workflow)
	return ok && current == pinned, nil
}

func executionFailure(err error) tasks.Status {
	switch {
	case errors.Is(err, agents.ErrUncertain):
		return tasks.Interrupted
	case errors.Is(err, context.Canceled), errors.Is(err, storage.ErrCancelRequested):
		return tasks.Cancelled
	default:
		return tasks.Failed
	}
}

// workspaceEvidence returns the snapshot hash and the diff of the workspace against base.
func workspaceEvidence(ctx context.Context, ws workspaces.Workspace, workspace, artifacts, base string) (string, []byte, error) {
	diff, err := ws.Evidence(ctx, workspace, artifacts, base)
	if err != nil {
		return "", nil, err
	}
	return hashJSON([]string{base, string(diff)}), diff, nil
}

func (s *Hub) checkSnapshot(ctx context.Context, workspace, artifacts, base, expected string) bool {
	snapshot, _, err := workspaceEvidence(ctx, s.ws, workspace, artifacts, base)
	return err == nil && snapshot == expected
}

func writeArtifact(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".artifact-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
