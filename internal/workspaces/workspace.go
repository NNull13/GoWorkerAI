package workspaces

import (
	"context"
	"errors"
	"strings"
)

// ErrNoChanges reports that a workspace has no content changes to deliver.
var ErrNoChanges = errors.New("no changes to deliver")

// ErrMoved reports that a branch no longer has the tip a merge was built on.
var ErrMoved = errors.New("the target branch moved")

// ConflictError reports that a merge has conflicts in Files.
type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string {
	return "the merge conflicts in " + strings.Join(e.Files, ", ")
}

// Workspace isolates the files a task changes and captures evidence of those changes.
//
// Implementations must be safe for concurrent use and must not alter the
// project checkout or stage changes inside a task workspace.
type Workspace interface {
	// Ensure creates the workspace at path from the tip of branch, or from the
	// project's current revision when branch is empty. It returns the branch
	// the workspace started from, if any. It is a no-op that returns no branch
	// when path already exists.
	Ensure(ctx context.Context, project, path, branch string) (string, error)
	// Remove deletes the workspace at path, including uncommitted changes.
	// It is a no-op when path does not exist.
	Remove(ctx context.Context, project, path string) error
	// Base returns the revision that evidence is measured against. When first
	// is true and no base is recorded under artifacts, it records the current
	// revision; otherwise a missing or invalid record is an error.
	Base(ctx context.Context, path, artifacts string, first bool) (string, error)
	// Evidence returns the binary-safe patch from base to the current
	// workspace content, including untracked files. It is deterministic for
	// identical content and bounded in size.
	Evidence(ctx context.Context, path, artifacts, base string) ([]byte, error)
	// Deliver commits workspace content measured against base to a new local
	// branch and returns its commit. It fails if the branch exists and leaves
	// the project checkout, index, and HEAD untouched.
	Deliver(ctx context.Context, project, path, artifacts, base, branch, message string) (commit string, err error)
}
