package workspaces

import "context"

// PullRequest is a request to bring a branch into another one.
type PullRequest struct {
	Number       int
	URL          string
	Title        string
	Body         string
	Branch, Into string
	// Commit is its last one.
	Commit string
	Draft  bool
	// State is open, closed or merged.
	State string
	// Checks is passed, failed, pending, or empty when it has none.
	Checks string
}

// Values of PullRequest.State and PullRequest.Checks.
const (
	PullRequestOpen = "open"

	ChecksPassed  = "passed"
	ChecksFailed  = "failed"
	ChecksPending = "pending"
)

// PullRequests opens and changes the pull requests of the remote of a project.
type PullRequests interface {
	// Find returns the open pull request of a branch, or nil.
	Find(ctx context.Context, project, branch string) (*PullRequest, error)
	// View reads a pull request by its number or address.
	View(ctx context.Context, project, ref string) (PullRequest, error)
	// Open opens a pull request with the branch, texts and draft state of pr.
	Open(ctx context.Context, project string, pr PullRequest) error
	// Ready takes a pull request out of draft.
	Ready(ctx context.Context, project, ref string) error
}

// Pusher is a workspace adapter that can send a commit to a branch of the remote.
type Pusher interface {
	// CheckBranchName refuses what Git does not take as the name of a branch.
	CheckBranchName(ctx context.Context, project, branch string) error
	// PushNew makes a branch and never moves one. It fails when the branch has
	// another commit, and makes nothing when it already had this one.
	PushNew(ctx context.Context, project, branch, commit string) (created bool, err error)
	// Push makes a branch or moves it, and never leaves commits out.
	Push(ctx context.Context, project, branch, commit string) (created bool, err error)
}
