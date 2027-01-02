package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// startCommit returns the commit the workspace of the task starts from, empty for
// the tip of the project's branch.
func (r *TaskRun) startCommit(ctx context.Context) (string, error) {
	if r.branch != nil {
		return r.branch.start.Snapshot, nil
	}
	if r.task.BaseTaskID == "" {
		return "", nil
	}
	resolution, err := r.Runner.Deliverer.Resolution(ctx, r.task)
	if err != nil {
		return "", err
	}
	if resolution != nil {
		return resolution.Start, nil
	}
	base, err := r.Runner.Store.Get(ctx, r.task.BaseTaskID)
	if err != nil {
		return "", err
	}
	if base.Delivery == nil {
		return "", fmt.Errorf("base task %s has no delivered commit", base.ID)
	}
	return base.Delivery.Commit, nil
}

// workStarter opens workspaces that start with changes that someone already made.
type workStarter interface {
	FindWork(ctx context.Context, project, branch, name string) (workspaces.Work, error)
	EnsureWork(ctx context.Context, project, path, branch string, work workspaces.Work) (string, error)
}

// findWork finds the changes that the workspace of a task starts with, if its
// workflow asks for them and the workspace is still to be made.
func (h *Runner) findWork(ctx context.Context, r *TaskRun) (workspaces.Work, error) {
	name := r.workflow.WorkName(r.task.Inputs)
	// A resolution starts from its merge, not from the branch of an input.
	if name == "" || r.task.BaseTaskID != "" {
		return workspaces.Work{}, nil
	}
	if _, err := os.Stat(r.Tree.Path); err == nil {
		return workspaces.Work{}, nil
	}
	ws, ok := h.Workspaces.(workStarter)
	if !ok {
		return workspaces.Work{}, errors.New("workspace cannot start from a branch or a pull request")
	}
	return ws.FindWork(ctx, r.project.Root, r.project.BaseBranch, name)
}

// openWorkspace makes sure that the task has its workspace and reports whether
// it had to create it.
func (r *TaskRun) openWorkspace(ctx context.Context) (created bool, err error) {
	h := r.Runner
	if err := h.Deliverer.WaitForDelivery(ctx, r.Tree.Path, r.project.Root); err != nil {
		return false, err
	}
	start, err := r.startCommit(ctx)
	if err != nil {
		return false, err
	}
	work, err := h.findWork(ctx, r)
	if err != nil {
		return false, err
	}
	h.GitLock.Lock()
	var branch string
	if ws, ok := h.Workspaces.(workStarter); ok && work != (workspaces.Work{}) {
		branch, err = ws.EnsureWork(ctx, r.project.Root, r.Tree.Path, r.project.BaseBranch, work)
	} else {
		branch, err = h.Workspaces.Ensure(ctx, r.project.Root, r.Tree.Path, r.project.BaseBranch, start)
	}
	h.GitLock.Unlock()
	if err != nil {
		return false, err
	}
	if branch != "" {
		if err := r.record(ctx, tasks.WorkspaceCreated, r.task.Step, delivery.WorkspaceCreated{Branch: branch}); err != nil {
			return false, err
		}
	}
	if err := os.MkdirAll(r.Tree.Artifacts, 0o700); err != nil {
		return false, err
	}
	if r.Tree.Base, err = h.Workspaces.Base(ctx, r.project.Root, r.Tree.Path, r.Tree.Artifacts); err != nil {
		return branch != "", err
	}
	if branch != "" && r.branch != nil {
		err = r.saveInherited(ctx)
	}
	return branch != "", err
}

// rulesReader reads the instructions of a project for whoever works in it.
type rulesReader interface {
	Rules(ctx context.Context, project, commit string, native ...string) (string, error)
}

// projectRules returns the instructions of the project at the commit where the
// task started. The changes of a task, or of the pull request that it reviews,
// cannot rewrite them for its own agents.
func (r *TaskRun) projectRules(ctx context.Context, adapter string) (string, error) {
	reader, ok := r.Tree.Workspaces.(rulesReader)
	if !ok {
		return "", nil
	}
	base := r.Tree.Base
	if r.branch != nil {
		// A branch starts from a commit that already has the changes of its task.
		base = r.branch.start.Base
	}
	var native []string
	switch adapter {
	case "codex":
		native = []string{"AGENTS.md"}
	case "antigravity":
		native = []string{"AGENTS.md", "GEMINI.md"}
	}
	return reader.Rules(ctx, r.Tree.Project, base, native...)
}

// capture saves the changes of the workspace next to the step's log, and adds
// their snapshot and path to the evidence of the step.
func (r *TaskRun) capture(ctx context.Context, data *workflows.StepEvidence) error {
	snapshot, report, err := r.Tree.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("capture workspace: %w", err)
	}
	logAbs, err := r.Runner.Files.Absolute(data.Log)
	if err != nil {
		return fmt.Errorf("resolve step log: %w", err)
	}
	reportPath := filepath.Join(filepath.Dir(logAbs), data.Step+".diff")
	if err := statedir.WriteFile(reportPath, report); err != nil {
		return err
	}
	reportRel, err := r.Runner.Files.Relative(reportPath)
	if err != nil {
		return err
	}
	data.Snapshot, data.Report = snapshot, reportRel
	return nil
}

// readOnlyWorkspace tells what changed since a read-only step began.
type readOnlyWorkspace interface {
	BeginReadOnly(ctx context.Context, project, path, artifacts, base, step string) error
	CheckReadOnly(ctx context.Context, project, path, artifacts, base string) (step string, files []string, err error)
}

// checkReadOnly fails when the read-only step that ran last changed files. index
// is the position of the task.
func (r *TaskRun) checkReadOnly(ctx context.Context, index int) error {
	ws, ok := r.Tree.Workspaces.(readOnlyWorkspace)
	if !ok {
		return nil
	}
	step, files, err := ws.CheckReadOnly(ctx, r.Tree.Project, r.Tree.Path, r.Tree.Artifacts, r.Tree.Base)
	if err != nil || len(files) == 0 {
		return err
	}
	r.output.RecordReason(ctx, step, index, output.ReasonReadOnlyChanged)
	var names []string
	for _, file := range files[:min(len(files), maxNamedFiles)] {
		names = append(names, strconv.Quote(file))
	}
	if more := len(files) - len(names); more > 0 {
		names = append(names, fmt.Sprintf("+%d", more))
	}
	return fmt.Errorf("%s: step %s changed files with read-only access: %s", output.ReasonReadOnlyChanged, step, strings.Join(names, ", "))
}
