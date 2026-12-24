package hub

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// worktree is the workspace of a task: the directory of the project it was made
// from, its own directory, that of its artifacts and the commit it started at.
type worktree struct {
	ws                             workspaces.Workspace
	project, path, artifacts, base string
}

// diff returns the changes since the start.
func (w worktree) diff(ctx context.Context) ([]byte, error) {
	return w.ws.Evidence(ctx, w.project, w.path, w.artifacts, w.base)
}

// snapshot returns the changes since the start and the digest that binds them.
func (w worktree) snapshot(ctx context.Context) (string, []byte, error) {
	diff, err := w.diff(ctx)
	if err != nil {
		return "", nil, err
	}
	return snapshotOf(w.base, diff), diff, nil
}

// matches reports whether the workspace still has the changes of a snapshot.
func (w worktree) matches(ctx context.Context, snapshot string) bool {
	now, _, err := w.snapshot(ctx)
	return err == nil && now == snapshot
}

// snapshotOf is the digest that binds a diff to the commit it starts from.
func snapshotOf(base string, diff []byte) string {
	return hashJSON([]string{base, string(diff)})
}

// capture saves the changes of the workspace next to the step's log, and adds
// their snapshot and path to the evidence of the step.
func (r *taskRun) capture(ctx context.Context, data *workflows.StepEvidence) error {
	snapshot, report, err := r.tree.snapshot(ctx)
	if err != nil {
		return fmt.Errorf("capture workspace: %w", err)
	}
	logAbs, err := r.hub.files.Absolute(data.Log)
	if err != nil {
		return fmt.Errorf("resolve step log: %w", err)
	}
	reportPath := filepath.Join(filepath.Dir(logAbs), data.Step+".diff")
	if err := statedir.WriteFile(reportPath, report); err != nil {
		return err
	}
	reportRel, err := r.hub.files.Relative(reportPath)
	if err != nil {
		return err
	}
	data.Snapshot, data.Report = snapshot, reportRel
	return nil
}
