package triggering

import (
	"context"
	"errors"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// triggerSource returns what polls t.
func (h *Poller) triggerSource(cat workflows.Catalog, id string, t workflows.Trigger) triggers.Source {
	if t.Finished != nil {
		return t.Finished.WithLog(&finishedLog{h, id, t})
	}
	if t.Git != nil {
		return t.Git.WithLog(h.commitLog(cat.Projects[t.Project].Root, t.Branch, t.Git.ReadsFiles()))
	}
	if t.Mail != nil {
		return h.mailbox(t.Mail)
	}
	if t.GitHub != nil {
		return t.GitHub.WithAPI(h.GitHubAPI)
	}
	if t.PullRequests != nil {
		return t.PullRequests.WithAPI(h.GitHubAPI)
	}
	return t.Schedule
}

// commitReader reads the commits that reach a branch.
type commitReader interface {
	NewCommits(ctx context.Context, project, branch, after, until string, files bool) (end string, commits []git.Commit, err error)
}

// commitLog reads a branch of the project at root. It leaves out what the hub
// delivered there for a task that a trigger started: otherwise a trigger on the
// branch that receives its own work would start tasks without end.
func (h *Poller) commitLog(root, branch string, files bool) git.Log {
	return func(ctx context.Context, after, until string) (string, []git.Commit, error) {
		source, ok := h.Workspaces.(commitReader)
		if !ok {
			return "", nil, errors.New("workspace does not support git triggers")
		}
		end, commits, err := source.NewCommits(ctx, root, branch, after, until, files)
		if err != nil || len(commits) == 0 {
			return end, nil, err
		}
		own, err := h.ownDeliveries(ctx, commits)
		if err != nil {
			return "", nil, err
		}
		return end, slices.DeleteFunc(commits, func(c git.Commit) bool { return slices.Contains(own, c.Hash) }), nil
	}
}

// ownDeliveries returns the hashes of the commits that the hub delivered for a
// task that a trigger started.
func (h *Poller) ownDeliveries(ctx context.Context, commits []git.Commit) ([]string, error) {
	hashes := make([]string, len(commits))
	for i, c := range commits {
		hashes[i] = c.Hash
	}
	return h.Store.TriggeredDeliveries(ctx, hashes)
}
