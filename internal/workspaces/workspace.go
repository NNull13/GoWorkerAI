package workspaces

import "context"

// Workspace isolates the files a task changes and captures evidence of those changes.
//
// Implementations must be safe for concurrent use and must not alter the
// project checkout or stage changes inside a task workspace.
type Workspace interface {
	// Ensure creates the workspace at path from the project's current
	// revision. It is a no-op when path already exists.
	Ensure(ctx context.Context, project, path string) error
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
}
