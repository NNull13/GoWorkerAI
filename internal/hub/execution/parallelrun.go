package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type branchWorkspace interface {
	Snapshot(ctx context.Context, project, path, artifacts, base, ref string) (string, error)
	Combine(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) error
}

func (r *TaskRun) branchStart(ctx context.Context, index int) (tasks.BranchStart, int64, error) {
	events, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.WorkflowSending, tasks.StepCompleted)
	if err != nil {
		return tasks.BranchStart{}, 0, err
	}
	var last int64
	if len(events) > 0 {
		last = events[len(events)-1].Seq
	}
	for _, event := range slices.Backward(events) {
		if event.Step != index {
			continue
		}
		if event.Kind == tasks.StepCompleted {
			break
		}
		var data tasks.BranchStart
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return data, 0, err
		}
		if data.Snapshot != "" {
			data.Through = event.Seq
			return data, last, nil
		}
	}
	return tasks.BranchStart{}, last, nil
}

func (r *TaskRun) startParallel(ctx context.Context, step workflows.Step, index int) ([]string, error) {
	start, last, err := r.branchStart(ctx, index)
	if err != nil {
		return nil, err
	}
	if start.Snapshot == "" {
		ws, ok := r.Runner.Workspaces.(branchWorkspace)
		if !ok {
			return nil, errors.New("workspace does not support parallel branches")
		}
		start.Ref = fmt.Sprintf("%s/%d/%d", workspaces.ParallelRefs(r.Tree.Path), index, last)
		r.Runner.GitLock.Lock()
		start.Snapshot, err = ws.Snapshot(ctx, r.Tree.Project, r.Tree.Path, r.Tree.Artifacts, r.Tree.Base, start.Ref)
		r.Runner.GitLock.Unlock()
		if err != nil {
			return nil, err
		}
		if err = r.record(ctx, tasks.WorkflowSending, index, start); err != nil {
			return nil, err
		}
		start, _, err = r.branchStart(ctx, index)
		if err != nil {
			return nil, err
		}
	}
	return r.Runner.Intake.SubmitBranches(ctx, r.task, step, start)
}

func (r *TaskRun) joinParallel(ctx context.Context, step workflows.Step, index int, children []tasks.Task) error {
	start, _, err := r.branchStart(ctx, index)
	if err != nil {
		return err
	}
	ws, ok := r.Runner.Workspaces.(branchWorkspace)
	if !ok {
		return errors.New("workspace does not support parallel branches")
	}
	var works []workspaces.Work
	var labels []string
	for i, child := range children {
		if child.Status == tasks.Succeeded && child.Delivery != nil {
			works = append(works, workspaces.Work{Start: start.Snapshot, Head: child.Delivery.Commit})
			labels = append(labels, step.Parallel[i].Name+" ("+child.Delivery.Branch+")")
		}
	}
	journal := filepath.Join(r.Tree.Artifacts, fmt.Sprintf(".parallel-%d", start.Through))
	if err := os.MkdirAll(journal, 0o700); err != nil {
		return err
	}
	r.Runner.GitLock.Lock()
	defer r.Runner.GitLock.Unlock()
	err = ws.Combine(ctx, r.Tree.Project, r.Tree.Path, journal, r.Tree.Base, works)
	var conflict *workspaces.WorkConflictError
	if errors.As(err, &conflict) {
		return fmt.Errorf("branch_conflict: %s and %s changed %s; branch work: %s", labels[conflict.First], labels[conflict.Second], strings.Join(conflict.Files, ", "), strings.Join(labels, ", "))
	}
	return err
}

func (r *TaskRun) loadBranch(ctx context.Context) error {
	if !tasks.IsParallelWorkflow(r.task.Workflow) {
		return nil
	}
	events, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.EventKind(tasks.Queued))
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return errors.New("branch admission is missing")
	}
	var admission struct {
		Branch *tasks.BranchStart `json:"branch_start"`
	}
	if err := json.Unmarshal(events[0].Data, &admission); err != nil {
		return err
	}
	if admission.Branch == nil {
		return errors.New("branch snapshot is missing")
	}
	r.branch = admission.Branch
	return nil
}

func (r *TaskRun) loadParentEvidence(ctx context.Context) error {
	if r.branch == nil {
		return nil
	}
	events, err := r.Runner.Store.Events(ctx, r.task.ParentID, tasks.StepCompleted)
	if err != nil {
		return err
	}
	for _, event := range events {
		if event.Seq >= r.branch.Through {
			break
		}
		var data workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return err
		}
		if _, _, local := r.workflow.Step(data.Step); !local {
			r.evidence.Latest[data.Step] = data
		}
	}
	return nil
}
