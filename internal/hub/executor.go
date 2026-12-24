package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// checkAdapter names the agent that runs a project check command.
const checkAdapter = "command"

func (h *Hub) run(ctx context.Context, task tasks.Task) {
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		h.complete(task, "", executionFailure(err), err)
		return
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		h.complete(task, "", tasks.Failed, err)
		return
	}
	artifacts := h.files.TaskArtifacts(task.ID)
	_, _, cleanupSession, err := h.startAgentSession(task, artifacts, cfg)
	if err != nil {
		h.complete(task, "", tasks.Failed, err)
		return
	}
	defer cleanupSession()
	project := cfg.Projects[task.Project]
	workflow := cfg.Workflows[task.Workflow]
	workspace := h.files.Workspace(task.ID)
	output := &attemptOutput{hub: h, task: task}
	output.resume = parseSessionRef(task.SessionID)
	status, err := h.execute(ctx, task, cfg, project, workflow, workspace, output)
	if status == tasks.Failed && ctx.Err() != nil {
		// A stop kills what the step ran, such as git, and the error need not
		// name the cancellation. The step goes on when a daemon starts.
		status, err = tasks.Cancelled, fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	switch status {
	case tasks.AwaitingApproval, tasks.Waiting:
		h.recordPendingUsage(task, &output.attemptLedger)
	case tasks.Paused:
		h.recordPendingUsage(task, &output.attemptLedger)
		if !h.pauseTask(task, &output.attemptLedger, err) {
			h.complete(task, project.Root, tasks.Failed, err)
		}
	default:
		h.complete(task, project.Root, status, err, output.takePendingUsage()...)
	}
}

func (h *Hub) execute(ctx context.Context, task tasks.Task, cfg workflows.Catalog, project workflows.Project, workflow workflows.Workflow, workspace string, output *attemptOutput) (tasks.Status, error) {
	if err := h.checkCancellation(ctx, task.ID); err != nil {
		return executionFailure(err), err
	}
	policy, ok := workflows.Authority(cfg, task.Project, task.Workflow)
	if !ok {
		return tasks.Failed, errors.New("task authority is absent from its revision")
	}
	if err := h.waitForDelivery(ctx, workspace, project.Root); err != nil {
		return executionFailure(err), err
	}
	start, err := h.startCommit(ctx, task)
	if err != nil {
		return executionFailure(err), err
	}
	h.gitMu.Lock()
	branch, err := h.ws.Ensure(ctx, project.Root, workspace, project.BaseBranch, start)
	h.gitMu.Unlock()
	if err != nil {
		return executionFailure(err), err
	}
	if branch != "" {
		created := workspaceCreated{Branch: branch}
		if err := h.recordStepObservation(ctx, task, tasks.WorkspaceCreated, task.Step, created); err != nil {
			return executionFailure(err), err
		}
	}
	artifacts := h.files.TaskArtifacts(task.ID)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return tasks.Failed, err
	}
	base, err := h.ws.Base(ctx, project.Root, workspace, artifacts)
	if err != nil {
		return executionFailure(err), err
	}
	evidence, approved, revision, err := h.restore(ctx, task.ID, workflow)
	if err != nil {
		return executionFailure(err), err
	}
	if branch != "" && (task.Step > 0 || revision != nil) {
		return tasks.Failed, errWorkspaceGone
	}
	if approved != nil {
		if !h.checkSnapshot(ctx, project.Root, workspace, artifacts, base, approved.Snapshot) || approved.Policy != policy {
			return tasks.Failed, errors.New("approved workspace or authority changed")
		}
	}
	if task.Step < 0 || task.Step > len(workflow.Steps) {
		return tasks.Failed, errors.New("task step is outside its workflow")
	}
	reviseTarget := nextGateRevise(workflow, task.Step, evidence.taken)
	// checkpoint follows the stored revision checkpoint as this attempt replaces it.
	checkpoint := task.ReviseSession
	if revision != nil && revision.named && !revision.quotaPaused {
		// A named revision uses its own checkpoint. The gate's legacy session
		// belongs to the last agent that ran before approval.
		output.resume = sessionRef{}
	}
	defer output.flushUsage(ctx)
	members, err := h.newMemberRun(ctx, task, cfg, workflow, evidence.taken)
	if err != nil {
		return executionFailure(err), err
	}
	defer members.release()
	var models modelRun
	// checked is the timing of the check run by the latest runStep, zero for any
	// other step.
	var checked checkTiming
	runStep := func(step workflows.Step, index, fixAttempt int, failure *checkError) (workflows.StepEvidence, string, error) {
		checked = checkTiming{}
		member := step.Profile
		if step.Kind == workflows.StepAgent && step.Role != "" {
			held, err := members.hold(ctx, step, index)
			if err != nil {
				return workflows.StepEvidence{}, "", err
			}
			member, step.Profile = held, cfg.Team[held].Profile
			step.CompletionStatus = cfg.Profiles[step.Profile].MaxContinues > 0
		}
		if step.From == nil {
			// The latest evidence; for a check, also the step it verified.
			for _, prior := range slices.Backward(workflow.Steps[:index]) {
				if _, ok := evidence.latest[prior.ID]; !ok {
					continue
				}
				step.From = slices.Insert(step.From, 0, prior.ID)
				if prior.Kind != workflows.StepCheck {
					break
				}
			}
		}
		digest := ""
		if step.Wake != nil && evidence.round.wake > 0 {
			var err error
			if digest, err = h.renderDigest(ctx, task, *step.Wake, evidence.round); err != nil {
				return workflows.StepEvidence{}, "", err
			}
		}
		feedback, resumeRevision := "", ""
		if revision != nil && revision.step == step.ID {
			feedback = revision.feedback
			// The checkpoint is the original run's session, so only the first run of
			// the step resumes it; a fix attempt starts its own conversation.
			if revision.named && !revision.quotaPaused && fixAttempt == 0 {
				resumeRevision = revisionSessionID(checkpoint, step.Profile, member)
			}
		}
		profile := cfg.Profiles[step.Profile]
		multiple := step.Kind == workflows.StepAgent && len(profile.Models) > 1
		var refused map[quotaKey]quotaWindow
		for {
			stream := stepOutput{attempt: output, id: step.ID, index: index, member: member, maxOutputBytes: profile.MaxOutputBytes, digest: digest, cut: evidence.cut}
			if refused == nil {
				// A revision checkpoint belongs to the model that wrote it; a fallback model starts fresh.
				stream.resumeRevision = resumeRevision
			}
			if multiple {
				if err := h.chooseModel(ctx, task, profile, &stream, &models, refused); err != nil {
					return workflows.StepEvidence{}, "", err
				}
			}
			data, err := h.executeStep(ctx, cfg, project, task, step, workspace, artifacts, base, evidence.latest, &stream, fixAttempt, failure, feedback)
			checked = stream.check
			if step.Kind != workflows.StepAgent || !errors.Is(err, agents.ErrQuota) || errors.Is(err, agents.ErrUncertain) {
				return data, stream.reviseSession, err
			}
			if !multiple {
				var quota *agents.QuotaError
				if profile.Model != "" || (errors.As(err, &quota) && quota.Scope == agents.QuotaProvider) {
					h.markModelQuota(profile.Adapter, profile.Model, err)
				}
				return data, stream.reviseSession, err
			}
			key, window := h.markModelQuota(profile.Adapter, stream.model, err)
			if refused == nil {
				refused = make(map[quotaKey]quotaWindow)
			}
			refused[key] = window
			for len(output.pending) > 0 {
				if err := h.db.RecordStepUsage(ctx, task.ID, task.AttemptID, output.pending[0]); err != nil {
					return workflows.StepEvidence{}, "", err
				}
				output.pending = output.pending[1:]
			}
			if err := h.requireStep(ctx, task, cfg, step.ID); err != nil {
				return workflows.StepEvidence{}, "", err
			}
		}
	}
	for index := task.Step; index < len(workflow.Steps); index++ {
		step := workflow.Steps[index]
		// A member place lasts through the agent step's check and repairs.
		members.settle(index)
		if step.Decision != nil || workflow.Route(index, evidence.taken) != workflows.RouteRuns {
			next, err := h.pass(ctx, task, cfg, workflow, index, evidence, func() ([]byte, error) {
				return h.ws.Evidence(ctx, project.Root, workspace, artifacts, base)
			})
			if err != nil {
				return executionFailure(err), err
			}
			evidence.cut = false
			index, reviseTarget = next-1, nextGateRevise(workflow, next, evidence.taken)
			continue
		}
		if err := h.requireStep(ctx, task, cfg, step.ID); err != nil {
			return executionFailure(err), err
		}
		if step.Kind == workflows.StepApproval {
			output.flushUsage(ctx)
			if err := h.gate(ctx, task, cfg, index, project.Root, workspace, artifacts, base, policy, output.sessionToKeep(), workflow, evidence); err != nil {
				return executionFailure(err), err
			}
			return tasks.AwaitingApproval, nil
		}
		data, session, err := runStep(step, index, 0, nil)
		var fixStep workflows.Step
		if step.Kind == workflows.StepCheck && index > 0 && workflow.Steps[index-1].In == step.In {
			// Under another path the previous step may not have run.
			fixStep = workflow.Steps[index-1]
		}
		for attempt := 1; err != nil; attempt++ {
			var failed *checkError
			if !errors.As(err, &failed) {
				break
			}
			failed.checkTiming = checked
			retry := attempt <= fixStep.MaxFixAttempts
			if retry {
				// Keep the failed check's snapshot before the agent can change it.
				if err := h.captureStepEvidence(ctx, project.Root, workspace, artifacts, base, &failed.StepEvidence); err != nil {
					return executionFailure(err), err
				}
			}
			if err := h.classifyCheck(ctx, failed, project, fixStep.Context.ResolveTouches(task.Inputs), workspace, artifacts, base, retry); err != nil {
				return executionFailure(err), err
			}
			if err := h.recordStepObservation(ctx, task, tasks.CheckFailed, index, failed); err != nil {
				return executionFailure(err), err
			}
			if failed.ScopeResult == checks.ScopeOut {
				return tasks.Failed, fmt.Errorf("check_failed_out_of_scope: step %s; see %s", failed.Step, failed.Log)
			}
			if !retry {
				break
			}
			evidence.add(failed.StepEvidence)
			if err := h.requireStep(ctx, task, cfg, fixStep.ID); err != nil {
				return executionFailure(err), err
			}
			started := struct {
				Step    string `json:"step"`
				Attempt int    `json:"attempt"`
			}{fixStep.ID, attempt}
			if err := h.recordStepObservation(ctx, task, tasks.FixAttemptStarted, index-1, started); err != nil {
				return executionFailure(err), err
			}
			fix, _, fixErr := runStep(fixStep, index-1, attempt, failed)
			if fixErr != nil {
				return executionFailure(fixErr), fixErr
			}
			h.recordPendingUsage(task, &output.attemptLedger)
			if err := h.recordStepObservation(ctx, task, tasks.FixAttemptCompleted, index-1, fix); err != nil {
				return executionFailure(err), err
			}
			evidence.add(fix)
			if err := h.requireStep(ctx, task, cfg, step.ID); err != nil {
				return executionFailure(err), err
			}
			data, _, err = runStep(step, index, attempt, nil)
		}
		if err != nil {
			return executionFailure(err), err
		}
		if step.Kind == workflows.StepCheck {
			passed := struct {
				Step string `json:"step"`
				checkTiming
			}{step.ID, checked}
			if err := h.recordStepObservation(ctx, task, tasks.CheckPassed, index, passed); err != nil {
				return executionFailure(err), err
			}
		}
		if step.Wake != nil {
			parked, err := h.parkCoordinator(ctx, task, data, output)
			if err != nil {
				return executionFailure(err), err
			}
			if parked {
				return tasks.Waiting, nil
			}
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return tasks.Failed, err
		}
		pending := output.takePendingUsage()
		completion := storage.StepCompletion{Evidence: payload, Rework: reworkRequest(workflow, step, data)}
		if step.ID == reviseTarget {
			completion.ReviseSession = &session
		}
		err = h.db.Advance(ctx, task.ID, task.AttemptID, completion, pending...)
		if errors.Is(err, storage.ErrReworkLimit) {
			// The rounds are spent: the task moves on and the approval shows the verdict.
			completion.Rework = nil
			err = h.db.Advance(ctx, task.ID, task.AttemptID, completion, pending...)
		}
		if err != nil {
			output.pending = append(pending, output.pending...)
			return executionFailure(err), err
		}
		if completion.ReviseSession != nil {
			checkpoint = session
		}
		evidence.add(data)
		if completion.Rework != nil {
			revision = evidence.rework(workflow, index)
			index = completion.Rework.Target - 1
			reviseTarget = nextGateRevise(workflow, completion.Rework.Target, evidence.taken)
		}
	}
	return tasks.Succeeded, nil
}

func (h *Hub) recordStepObservation(ctx context.Context, task tasks.Task, kind tasks.EventKind, index int, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return h.db.RecordAgentEvents(ctx, task.ID, task.AttemptID, []tasks.Event{{Kind: kind, Step: index, Data: payload}})
}

func (h *Hub) checkCancellation(ctx context.Context, id string) error {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return err
	}
	if task.Status == tasks.Cancelling {
		return storage.ErrCancelRequested
	}
	return nil
}

// requireStep refuses to run a step whose authority in the active revision
// differs from the task's own revision, so the task stops for a repin.
func (h *Hub) requireStep(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) error {
	if err := h.checkCancellation(ctx, task.ID); err != nil {
		return err
	}
	ok, err := h.sameStepAuthority(ctx, task, pinned, step)
	if err != nil {
		return err
	}
	if !ok {
		return &authorityError{step: step}
	}
	return nil
}

// sameStepAuthority reports whether step of task runs with the same authority
// in the active revision as in pinned, the task's own revision.
func (h *Hub) sameStepAuthority(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) (bool, error) {
	active, err := h.activeCatalog(ctx)
	if err != nil {
		return false, err
	}
	return workflows.SameStepAuthority(pinned, active, task.Project, task.Workflow, step), nil
}

// classifyFailure attributes a quota or login failure of an agent step to its
// provider for the pause. A failure the adapter did not classify runs the
// provider's login probe once; a signed-out answer turns it into a login
// failure that pauses the task instead of failing it.
func (h *Hub) classifyFailure(ctx context.Context, attempt *attemptOutput, provider, model string, err error) error {
	known := errors.Is(err, agents.ErrQuota) || errors.Is(err, agents.ErrLoginRequired)
	probe := h.providerProbes[provider]
	if !known && probe != nil && ctx.Err() == nil && !errors.Is(err, agents.ErrUncertain) {
		probeCtx, cancel := context.WithTimeout(ctx, providerProbeTimeout)
		defer cancel()
		if probe(probeCtx).Auth == agents.AuthSignedOut {
			err = fmt.Errorf("%w: %w", agents.ErrLoginRequired, err)
		}
	}
	switch {
	case errors.Is(err, agents.ErrQuota):
		attempt.quota = storage.QuotaNotice{Provider: provider, Model: model}
	case errors.Is(err, agents.ErrLoginRequired):
		attempt.quota = storage.QuotaNotice{Provider: provider, Reason: tasks.PauseLoginRequired}
	}
	return err
}

func executionFailure(err error) tasks.Status {
	switch {
	case errors.Is(err, agents.ErrUncertain):
		return tasks.Interrupted
	case errors.Is(err, agents.ErrQuota), errors.Is(err, agents.ErrLoginRequired),
		errors.As(err, new(*authorityError)), errors.As(err, new(*budgetError)), errors.As(err, new(*decisionError)):
		return tasks.Paused
	case errors.Is(err, context.Canceled), errors.Is(err, storage.ErrCancelRequested):
		return tasks.Cancelled
	default:
		return tasks.Failed
	}
}
