package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Digest is the SHA-256 of the canonical JSON of value.
func Digest(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Worktree is the workspace of a task: the directory of the project it was made
// from, its own directory, that of its artifacts and the commit it started at.
type Worktree struct {
	Workspaces                     workspaces.Workspace
	Project, Path, Artifacts, Base string
}

// Diff returns the changes since the start.
func (w Worktree) Diff(ctx context.Context) ([]byte, error) {
	return w.Workspaces.Evidence(ctx, w.Project, w.Path, w.Artifacts, w.Base)
}

// Snapshot returns the changes since the start and the digest that binds them.
func (w Worktree) Snapshot(ctx context.Context) (string, []byte, error) {
	diff, err := w.Diff(ctx)
	if err != nil {
		return "", nil, err
	}
	return SnapshotOf(w.Base, diff), diff, nil
}

// Matches reports whether the workspace still has the changes of a snapshot.
func (w Worktree) Matches(ctx context.Context, snapshot string) bool {
	now, _, err := w.Snapshot(ctx)
	return err == nil && now == snapshot
}

// SnapshotOf is the digest that binds a diff to the commit it starts from.
func SnapshotOf(base string, diff []byte) string {
	return Digest([]string{base, string(diff)})
}
