package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

// maxNewCommits bounds the commits that NewCommits reads.
const maxNewCommits = 100

// NewCommits returns the commits that reached branch after the commit after,
// newest first, and the commit where they end: until, or the tip of the branch
// when until is empty. Of a merge it returns the merge commit alone. It returns
// no commits when after is empty, and only the last one when the project no
// longer has after, as after a rewritten history. With files it also returns
// the paths that each commit changes; those of a merge are the ones it brings.
func (w *Workspace) NewCommits(ctx context.Context, project, branch, after, until string, files bool) (string, []triggers.Commit, error) {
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
	commits, err := readCommits(ctx, project, revs, limit, files)
	return until, commits, err
}

// RecentCommits returns the last commits of branch as NewCommits does, at most count.
func (w *Workspace) RecentCommits(ctx context.Context, project, branch string, count int, files bool) ([]triggers.Commit, error) {
	tip, err := w.BranchTip(ctx, project, branch)
	if err != nil {
		return nil, err
	}
	return readCommits(ctx, project, tip, count, files)
}

func readCommits(ctx context.Context, project, revs string, limit int, files bool) ([]triggers.Commit, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	const fields = 5
	args := []string{
		"-c", "core.quotePath=false", "log", "--first-parent", "--no-show-signature", "--no-color", "--encoding=UTF-8",
		"--max-count=" + strconv.Itoa(limit), "--format=tformat:%H%x00%an%x00%cI%x00%s%x00%B%x00",
	}
	if files {
		args = append(args, "--name-only", "--no-renames", "--diff-merges=first-parent")
	}
	out, err := run(ctx, project, nil, append(args, "--end-of-options", revs, "--")...)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.ToValidUTF8(string(out), "�"), "\x00")
	if len(parts)%fields != 1 {
		return nil, fmt.Errorf("git log returned %d fields", len(parts))
	}
	commits := make([]triggers.Commit, 0, len(parts)/fields)
	for ; len(parts) > fields; parts = parts[fields:] {
		// The files of a commit come after its message, in front of the next hash.
		_, hash := cutLast(parts[0])
		paths, last := cutLast(parts[fields])
		if len(parts) == fields+1 && last != "" {
			paths = append(paths, last)
		}
		at, err := time.Parse(time.RFC3339, parts[2])
		if err != nil {
			return nil, fmt.Errorf("read the date of a commit: %w", err)
		}
		commits = append(commits, triggers.Commit{
			Hash: hash, Author: parts[1], At: at, Title: parts[3], Message: strings.TrimSpace(parts[4]), Files: paths,
		})
	}
	return commits, nil
}

// cutLast splits the lines of a text into the ones before the last and the last.
func cutLast(text string) (before []string, last string) {
	lines := strings.Split(strings.Trim(text, "\n"), "\n")
	return lines[:len(lines)-1], lines[len(lines)-1]
}
