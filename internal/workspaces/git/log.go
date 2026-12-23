package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

// maxNewCommits bounds the commits that NewCommits reads.
const maxNewCommits = 100

// NewCommits returns the commits that reached branch after the commit after,
// newest first, and the commit where they end: until, or the tip of the branch
// when until is empty. Of a merge it returns the merge commit alone. It returns
// no commits when after is empty, and only the last one when the project no
// longer has after, as after a rewritten history.
func (w *Workspace) NewCommits(ctx context.Context, project, branch, after, until string) (string, []triggers.Commit, error) {
	if until == "" {
		tip, err := w.BranchTip(ctx, project, branch)
		if err != nil {
			return "", nil, err
		}
		until = tip
	}
	if after == "" {
		return until, nil, nil
	}
	revs, limit := after+".."+until, maxNewCommits
	known, err := w.HasCommit(ctx, project, after)
	if err != nil {
		return "", nil, err
	}
	if !known {
		revs, limit = until, 1
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	const fields = 4
	out, err := run(ctx, project, nil, "log", "--first-parent", "--no-show-signature", "--no-color", "--encoding=UTF-8",
		"--max-count="+strconv.Itoa(limit), "--format=tformat:%H%x00%an%x00%s%x00%B%x00", "--end-of-options", revs, "--")
	if err != nil {
		return "", nil, err
	}
	parts := strings.Split(strings.ToValidUTF8(string(out), "�"), "\x00")
	if len(parts)%fields != 1 {
		return "", nil, fmt.Errorf("git log returned %d fields", len(parts))
	}
	commits := make([]triggers.Commit, 0, len(parts)/fields)
	for ; len(parts) > fields; parts = parts[fields:] {
		commits = append(commits, triggers.Commit{
			Hash: strings.TrimSpace(parts[0]), Author: parts[1], Title: parts[2], Message: strings.TrimSpace(parts[3]),
		})
	}
	return until, commits, nil
}
