//go:build unix

package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// landTimeout bounds the update of a user's checkout. It is long because
// stopping git halfway would leave their files half updated.
const landTimeout = 5 * time.Minute

func branchRef(branch string) string { return "refs/heads/" + branch }

// BranchTip returns the commit of an existing local branch. The name must be
// written exactly as the branch is, also on a case-insensitive file system.
func (*Workspace) BranchTip(ctx context.Context, project, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	name, err := run(ctx, project, nil, "check-ref-format", "--branch", branch)
	if err != nil || strings.TrimSuffix(string(name), "\n") != branch {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	out, err := run(ctx, project, nil, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", branchRef(branch))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != branchRef(branch) {
			continue
		}
		if len(fields) > 2 {
			return "", fmt.Errorf("branch %s is an alias of %s", branch, fields[2])
		}
		return fields[1], nil
	}
	return "", fmt.Errorf("branch %s does not exist", branch)
}

// Contains reports whether branch has commit in its history.
func (w *Workspace) Contains(ctx context.Context, project, branch, commit string) (bool, error) {
	tip, err := w.BranchTip(ctx, project, branch)
	if err != nil {
		return false, err
	}
	return isAncestor(ctx, project, commit, tip)
}

// Undelivered returns the local branches under prefix whose tip is not in the
// history of branch. Without that branch it returns all of them.
func (*Workspace) Undelivered(ctx context.Context, project, prefix, branch string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	args := []string{"for-each-ref", "--format=%(refname)"}
	if branch != "" {
		if _, err := run(ctx, project, nil, "rev-parse", "--verify", "--quiet", branchRef(branch)+"^{commit}"); err == nil {
			args = append(args, "--no-merged="+branchRef(branch))
		}
	}
	out, err := run(ctx, project, nil, append(args, branchRef(prefix))...)
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.Lines(string(out)) {
		names = append(names, strings.TrimPrefix(strings.TrimSpace(line), branchRef("")))
	}
	return names, nil
}

func isAncestor(ctx context.Context, project, commit, tip string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, err := run(ctx, project, nil, "merge-base", "--is-ancestor", commit, tip)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// Merge commits the merge of commit into the tip of branch without moving
// any branch or touching any checkout. It returns that tip and the new
// commit, which is the tip itself when branch already has the work. squash
// leaves commit out of the parents. Conflicts return a
// *workspaces.ConflictError.
func (w *Workspace) Merge(ctx context.Context, project, branch, commit, message string, squash bool) (tip, merged string, err error) {
	if tip, err = w.BranchTip(ctx, project, branch); err != nil {
		return "", "", err
	}
	if done, err := isAncestor(ctx, project, commit, tip); err != nil || done {
		return tip, tip, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, err := mergeTree(ctx, project, nil, tip, commit)
	if err != nil {
		return "", "", err
	}
	tipTree, err := run(ctx, project, nil, "rev-parse", tip+"^{tree}")
	if err != nil {
		return "", "", err
	}
	if tree == strings.TrimSpace(string(tipTree)) {
		return tip, tip, nil
	}
	parents := []string{tip, commit}
	if squash {
		parents = parents[:1]
	}
	merged, err = commitTree(ctx, project, tree, message, parents...)
	return tip, merged, err
}

// mergeTree merges two commits of the project and returns the tree of the
// result, without touching any checkout. Conflicts return a
// *workspaces.ConflictError.
func mergeTree(ctx context.Context, project string, env []string, ours, theirs string) (string, error) {
	out, err := run(ctx, project, env, "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", ours, theirs)
	fields := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	if exitCode(err) == 1 && len(fields) > 1 {
		return fields[0], &workspaces.ConflictError{Files: fields[1:]}
	}
	return fields[0], err
}

// MergeConflict commits the merge of the tip of branch into commit, conflict
// markers included, with both as parents, and keeps it under a private ref.
// The markers are labelled with commit and the tip. choices are the conflicting
// files that have no markers. Without a conflict start is empty and nothing is
// written.
func (w *Workspace) MergeConflict(ctx context.Context, project, branch, commit, message string) (tip, start string, files, choices []string, err error) {
	if tip, err = w.BranchTip(ctx, project, branch); err != nil {
		return "", "", nil, nil, err
	}
	if done, err := isAncestor(ctx, project, commit, tip); err != nil || done {
		return tip, "", nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, err := mergeTree(ctx, project, nil, commit, tip)
	conflict, ok := errors.AsType[*workspaces.ConflictError](err)
	if !ok {
		return tip, "", nil, nil, err
	}
	if start, err = commitTree(ctx, project, tree, message, commit, tip); err != nil {
		return "", "", nil, nil, err
	}
	marked, err := w.Unresolved(ctx, project, start, commit, tip)
	if err != nil {
		return "", "", nil, nil, err
	}
	for _, file := range conflict.Files {
		if !slices.Contains(marked, file) {
			choices = append(choices, file)
		}
	}
	_, err = run(ctx, project, nil, "update-ref", "--no-deref", "refs/goworker/resolve/"+start, start)
	return tip, start, conflict.Files, choices, err
}

// Unresolved returns the files of commit that still have a conflict marker of
// the merge of ours and theirs.
func (*Workspace) Unresolved(ctx context.Context, project, commit, ours, theirs string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := run(ctx, project, nil, "grep", "--no-color", "-I", "-l", "-z", "-e", "^<<<<<<< "+ours, "-e", "^>>>>>>> "+theirs, commit, "--")
	if exitCode(err) == 1 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for name := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		files = append(files, strings.TrimPrefix(name, commit+":"))
	}
	return files, nil
}

// CreateBranch creates branch at commit. One that is already there is fine.
func (w *Workspace) CreateBranch(ctx context.Context, project, branch, commit string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, err := run(ctx, project, nil, "update-ref", "--no-deref", branchRef(branch), commit, "")
	if tip, tipErr := w.BranchTip(ctx, project, branch); tipErr == nil && tip == commit {
		return nil
	}
	return err
}

// Checkout replaces path with a new workspace at commit that knows branch.
func (w *Workspace) Checkout(ctx context.Context, project, path, commit, branch string) error {
	if err := w.Remove(ctx, project, path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	return create(ctx, project, path, commit, branch, "")
}

// CheckTarget returns the path of the checkout that has branch checked out,
// or "" if none has. It fails when moving the branch to commit would disturb
// that checkout: a tracked file has uncommitted changes, a file that Git does
// not track is in the way of commit, or a rebase of the branch is going on.
func (*Workspace) CheckTarget(ctx context.Context, project, branch, commit string) (string, error) {
	paths, err := checkouts(ctx, project, branch)
	if err != nil {
		return "", err
	}
	if err := checkRebase(ctx, project, branch); err != nil {
		return "", err
	}
	switch len(paths) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", fmt.Errorf("branch %s is checked out in several places: %s", branch, strings.Join(paths, ", "))
	}
	statusCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	status, err := run(statusCtx, paths[0], nil, "status", "--porcelain=v1", "--untracked-files=no")
	if err != nil {
		return "", fmt.Errorf("branch %s is checked out in %s: %w", branch, paths[0], err)
	}
	if len(status) != 0 {
		return "", fmt.Errorf("branch %s is checked out in %s with uncommitted changes (%s); commit or undo them first",
			branch, paths[0], changedFiles(string(status)))
	}
	// Git applies its own rules here, without touching any file.
	if _, err := run(statusCtx, paths[0], nil, "read-tree", "--dry-run", "-m", "-u", "HEAD", commit); err != nil {
		return "", fmt.Errorf("branch %s is checked out in %s, where the work does not fit; move the file away first: %w", branch, paths[0], err)
	}
	return paths[0], nil
}

// changedFiles names the first files of a git status --porcelain and counts
// the rest.
func changedFiles(status string) string {
	lines := strings.Split(strings.TrimRight(status, "\n"), "\n")
	for i, line := range lines {
		lines[i] = line[min(3, len(line)):] // after the two state letters and a space
	}
	return firstNames(lines)
}

// firstNames joins the first names and counts the rest.
func firstNames(names []string) string {
	const shown = 3
	if more := len(names) - shown; more > 0 {
		names = append(slices.Clone(names[:shown]), fmt.Sprintf("and %d more", more))
	}
	return strings.Join(names, ", ")
}

// checkouts lists the worktrees of project that have branch checked out.
func checkouts(ctx context.Context, project, branch string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := run(ctx, project, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	path := ""
	for field := range strings.SplitSeq(string(out), "\x00") {
		if value, ok := strings.CutPrefix(field, "worktree "); ok {
			path = value
		} else if field == "branch "+branchRef(branch) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// checkRebase fails while a worktree of project rebases branch: git then
// lists the worktree as detached, and moves the branch when the rebase ends.
func checkRebase(ctx context.Context, project, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := run(ctx, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	common := strings.TrimSuffix(string(out), "\n")
	dirs := []string{common}
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		dirs = append(dirs, filepath.Join(common, "worktrees", entry.Name()))
	}
	for _, dir := range dirs {
		for _, state := range []string{"rebase-merge", "rebase-apply"} {
			head, err := os.ReadFile(filepath.Join(dir, state, "head-name"))
			if err == nil && strings.TrimSpace(string(head)) == branchRef(branch) {
				return fmt.Errorf("branch %s is being rebased; finish or abort the rebase first", branch)
			}
		}
	}
	return nil
}

// Land moves branch from tip to commit, a descendant of tip. A checkout of the
// branch must pass CheckTarget and is fast-forwarded with it, never reset. It returns
// workspaces.ErrMoved, changing nothing, when the branch is no longer at tip.
func (w *Workspace) Land(ctx context.Context, project, branch, tip, commit string) error {
	if current, err := w.BranchTip(ctx, project, branch); err != nil {
		return err
	} else if current != tip {
		return workspaces.ErrMoved
	}
	path, err := w.CheckTarget(ctx, project, branch, commit)
	if err != nil {
		return err
	}
	moveCtx, cancel := context.WithTimeout(ctx, landTimeout)
	defer cancel()
	if path == "" {
		_, err = run(moveCtx, project, nil, "update-ref", "--no-deref", branchRef(branch), commit, tip)
	} else {
		// These flags override configuration that would stash, squash or
		// replace ignored files.
		_, err = run(moveCtx, path, nil, "merge", "--ff-only", "--no-squash", "--no-autostash", "--no-overwrite-ignore", "--quiet", commit)
	}
	current, tipErr := w.BranchTip(ctx, project, branch)
	if tipErr != nil {
		return errors.Join(err, tipErr)
	}
	landed, tipErr := isAncestor(ctx, project, commit, current)
	switch {
	case tipErr != nil:
		return errors.Join(err, tipErr)
	case landed:
		return nil
	case current != tip:
		return workspaces.ErrMoved
	case err != nil:
		return err
	default:
		return fmt.Errorf("branch %s did not move: the checkout in %s changed branch", branch, path)
	}
}

// DeleteBranch deletes branch if it still points at commit and no checkout
// uses it. A missing branch is not an error.
func (*Workspace) DeleteBranch(ctx context.Context, project, branch, commit string) error {
	paths, err := checkouts(ctx, project, branch)
	if err != nil {
		return err
	}
	if len(paths) > 0 {
		return fmt.Errorf("branch %s is checked out in %s", branch, strings.Join(paths, ", "))
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	refs, err := run(ctx, project, nil, "for-each-ref", "--format=%(refname)", branchRef(branch))
	if err != nil || !slices.Contains(strings.Fields(string(refs)), branchRef(branch)) {
		return err
	}
	_, err = run(ctx, project, nil, "update-ref", "--no-deref", "-d", branchRef(branch), commit)
	return err
}
