package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// branchWorkspace opens and joins the branches of a parallel step.
type branchWorkspace interface {
	Snapshot(ctx context.Context, project, path, artifacts, base, ref string) (string, error)
	Combine(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) error
}

var errNoBranches = errors.New("workspace does not support parallel branches")

// maxConflictFiles bounds the files that a conflict of branches names.
const maxConflictFiles = 10

// branchStart returns where the branches of this round of the step at position
// index start, as far as it is recorded. last is the latest event that can
// begin or end a round, so a ref named after it belongs to one round.
func (r *TaskRun) branchStart(ctx context.Context, index int) (start tasks.BranchStart, last int64, err error) {
	events, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.WorkflowSending, tasks.StepCompleted)
	if err != nil || len(events) == 0 {
		return start, 0, err
	}
	last = events[len(events)-1].Seq
	for _, event := range slices.Backward(events) {
		if event.Step != index {
			continue
		}
		if event.Kind == tasks.StepCompleted {
			break
		}
		if err := json.Unmarshal(event.Data, &start); err != nil {
			return start, 0, err
		}
		if start.Snapshot != "" {
			start.Through = event.Seq
		}
		break
	}
	return start, last, nil
}

// startParallel takes a snapshot of the workspace, once in each round, and
// submits the branches that start from it. A run that was cut finds the same
// snapshot and the same children.
func (r *TaskRun) startParallel(ctx context.Context, step workflows.Step, index int) ([]string, error) {
	start, last, err := r.branchStart(ctx, index)
	if err != nil {
		return nil, err
	}
	if start.Ref == "" {
		// The ref is recorded before it exists, so the end of the task finds it
		// wherever the daemon stops.
		start.Ref = fmt.Sprintf("refs/goworker/parallel/%x/%d", sha256.Sum256([]byte(r.Tree.Path)), last)
		if err := r.record(ctx, tasks.WorkflowSending, index, start); err != nil {
			return nil, err
		}
	}
	if start.Snapshot == "" {
		ws, ok := r.Runner.Workspaces.(branchWorkspace)
		if !ok {
			return nil, errNoBranches
		}
		start.Base = r.Tree.Base
		r.Runner.GitLock.Lock()
		start.Snapshot, err = ws.Snapshot(ctx, r.Tree.Project, r.Tree.Path, r.Tree.Artifacts, r.Tree.Base, start.Ref)
		r.Runner.GitLock.Unlock()
		if err != nil {
			return nil, err
		}
		if err := r.record(ctx, tasks.WorkflowSending, index, start); err != nil {
			return nil, err
		}
		if start, _, err = r.branchStart(ctx, index); err != nil {
			return nil, err
		}
	}
	return r.Runner.Intake.SubmitBranches(ctx, r.task, step, start)
}

// joinParallel brings the changes of the branches that succeeded to the
// workspace, in the order of the workflow. A join that was cut goes on where it
// stopped.
func (r *TaskRun) joinParallel(ctx context.Context, index int, children []tasks.Task) error {
	start, _, err := r.branchStart(ctx, index)
	if err != nil {
		return err
	}
	var works []workspaces.Work
	var names, kept []string
	for _, child := range children {
		if child.Status == tasks.Succeeded && child.Delivery != nil {
			name, _ := child.Branch()
			works = append(works, workspaces.Work{Start: start.Snapshot, Head: child.Delivery.Commit})
			names = append(names, name)
			kept = append(kept, name+" in "+child.Delivery.Branch)
		}
	}
	if len(works) == 0 {
		return nil
	}
	ws, ok := r.Runner.Workspaces.(branchWorkspace)
	if !ok {
		return errNoBranches
	}
	journal := filepath.Join(r.Tree.Artifacts, fmt.Sprintf(".parallel-%d", start.Through))
	if err := os.MkdirAll(journal, 0o700); err != nil {
		return err
	}
	r.Runner.GitLock.Lock()
	defer r.Runner.GitLock.Unlock()
	err = ws.Combine(ctx, r.Tree.Project, r.Tree.Path, journal, r.Tree.Base, works)
	if conflict, ok := errors.AsType[*workspaces.WorkConflictError](err); ok {
		files := conflict.Files
		if more := len(files) - maxConflictFiles; more > 0 {
			files = append(slices.Clone(files[:maxConflictFiles]), fmt.Sprintf("and %d more", more))
		}
		return fmt.Errorf("branch_conflict: %s and %s changed %s; the work of each branch stays on its own Git branch: %s",
			names[conflict.First], names[conflict.Second], strings.Join(files, ", "), strings.Join(kept, ", "))
	}
	return err
}

// dropSnapshots deletes the snapshots of the rounds that are joined and
// recorded. One that stays goes with the workspace.
func (r *TaskRun) dropSnapshots(ctx context.Context) {
	if err := r.Runner.Deliverer.DropSnapshots(ctx, r.task.ID, r.Tree.Project, false); err != nil {
		log.Printf("task %s: delete the snapshots of its joined branches, will retry: %v", r.task.ID, err)
	}
}

// origin is what a branch has from the task that opened it, which waits at the
// parallel step meanwhile.
type origin struct {
	start    tasks.BranchStart
	parent   tasks.Task
	workflow workflows.Workflow
	// latest names the evidence that a step of the branch reads when it declares
	// none and no step of the branch gave any.
	latest []string
}

// loadBranch finds the origin of a task that runs a branch.
func (r *TaskRun) loadBranch(ctx context.Context) error {
	if !tasks.IsParallelWorkflow(r.task.Workflow) {
		return nil
	}
	events, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.EventKind(tasks.Queued))
	if err != nil {
		return err
	}
	var admission struct {
		Branch tasks.BranchStart `json:"branch_start"`
	}
	if len(events) > 0 {
		if err := json.Unmarshal(events[0].Data, &admission); err != nil {
			return err
		}
	}
	if admission.Branch.Snapshot == "" {
		return errors.New("the admission of the branch has no snapshot to start from")
	}
	parent, err := r.Runner.Store.Get(ctx, r.task.ParentID)
	if err != nil {
		return err
	}
	r.branch = &origin{start: admission.Branch, parent: parent, workflow: r.Cfg.TaskWorkflow(parent.Project, parent.Workflow)}
	return nil
}

// inherit adds what the parent knows before its parallel step: the results of
// its steps, and what people and rails already asked for.
func (r *TaskRun) inherit(ctx context.Context) error {
	b := r.branch
	if b == nil {
		return nil
	}
	past, err := r.Runner.restore(ctx, b.parent.ID, b.workflow)
	if err != nil {
		return err
	}
	b.latest = latestSteps(b.workflow.Steps[:b.parent.Step], past.evidence.Latest, nil)
	maps.Copy(r.evidence.Latest, past.evidence.Latest)
	r.evidence.Asked = append(past.evidence.Asked, r.evidence.Asked...)
	r.evidence.Railed = append(past.evidence.Railed, r.evidence.Railed...)
	var chosen models.Run
	if err := chosen.Restore(ctx, r.Runner.Store, b.parent); err != nil {
		return err
	}
	r.members.Parent, err = r.Runner.Assigner.NewRun(ctx, b.parent, r.Cfg, b.workflow, past.evidence.Taken, &chosen)
	r.members.ParentStep = b.parent.Step
	return err
}

// saveInherited leaves the changes that the parent made before the branch where
// its agents can read them: the workspace starts from a commit that has them.
func (r *TaskRun) saveInherited(ctx context.Context) error {
	before := r.Tree
	before.Base = r.branch.start.Base
	diff, err := before.Diff(ctx)
	if err != nil || len(diff) == 0 {
		return err
	}
	return os.WriteFile(filepath.Join(r.Tree.Path, workspaces.WorkDiffFile), diff, 0o600)
}

// inheritsChanges reports whether saveInherited left changes to read.
func (r *TaskRun) inheritsChanges() bool {
	if r.branch == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(r.Tree.Path, workspaces.WorkDiffFile))
	return err == nil
}
