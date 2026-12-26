package workspaces

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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

// ErrDiverged reports that a workspace has neither the content that some works
// started from nor the one that combining them gives.
var ErrDiverged = errors.New("the workspace changed since the works started")

// WorkConflictError reports that two works change Files in ways that do not fit
// together. First and Second are the positions of the works in the list that
// was combined, counted from 0.
type WorkConflictError struct {
	First, Second int
	Files         []string
}

func (e *WorkConflictError) Error() string {
	return fmt.Sprintf("the works %d and %d conflict in %s", e.First, e.Second, strings.Join(e.Files, ", "))
}

// ParallelRefs is the private Git namespace of the snapshots of a workspace.
func ParallelRefs(path string) string {
	return fmt.Sprintf("refs/goworker/parallel/%x", sha256.Sum256([]byte(path)))
}

// Work is a change that someone already made: the commit where it started and
// its last one.
type Work struct{ Start, Head string }

// WorkDiffFile holds, in a workspace that starts with work, the diff of it. It is
// in the repository of the workspace, so it is not part of the changes.
const WorkDiffFile = ".git/changes.diff"

// Workspace isolates the files a task changes and captures evidence of those changes.
//
// A workspace has its own repository, which its task may change at will: what
// is in it can affect neither the project nor the evidence. Implementations
// must be safe for concurrent use and must not alter the project checkout or
// stage changes inside a task workspace.
type Workspace interface {
	// Ensure creates the workspace at path from commit, or from the tip of
	// branch when commit is empty. An empty branch is the project's current
	// one. It returns that branch, if any. It is a no-op that returns no
	// branch when path already exists.
	Ensure(ctx context.Context, project, path, branch, commit string) (string, error)
	// Remove deletes the workspace at path, including uncommitted changes.
	// It is a no-op when path does not exist.
	Remove(ctx context.Context, project, path string) error
	// Base returns the revision that evidence is measured against: the one the
	// workspace was created from. It is recorded under artifacts.
	Base(ctx context.Context, project, path, artifacts string) (string, error)
	// Evidence returns the binary-safe patch from base to the current
	// workspace content, including untracked files. It is deterministic for
	// identical content and bounded in size.
	Evidence(ctx context.Context, project, path, artifacts, base string) ([]byte, error)
	// Deliver commits workspace content measured against base to a new local
	// branch and returns the branch and its commit. If the project already has
	// a branch of that name with other content, the new one gets the next free
	// name. It leaves the project checkout, index, and HEAD untouched.
	Deliver(ctx context.Context, project, path, artifacts, base, branch, message string) (name, commit string, err error)
}
