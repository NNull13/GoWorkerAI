//go:build unix

package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

const (
	remoteName    = "origin"
	remoteTimeout = 2 * time.Minute
)

var pullRequestURL = regexp.MustCompile(`^https://[^/]+/([^/]+/[^/]+)/pull/(\d+)(?:[/?#].*)?$`)

// FindWork finds the changes that name refers to and the commit of branch where
// they started. A name is a local branch, a branch of the remote, or a pull
// request: its number, with or without #, or its address. Only a pull request
// asks the remote.
func (*Workspace) FindWork(ctx context.Context, project, branch, name string) (workspaces.Work, error) {
	if name = strings.TrimSpace(name); name == "" {
		return workspaces.Work{}, errors.New("no branch or pull request was given")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	if branch == "" {
		head, err := run(ctx, project, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil && exitCode(err) != 1 {
			return workspaces.Work{}, err
		}
		branch = strings.TrimSpace(string(head))
	}
	// What the project has of the branch may be behind the remote, or ahead of it.
	bases := []string{branchRef(branch), "refs/remotes/" + remoteName + "/" + branch}
	repository, number := "", strings.TrimPrefix(name, "#")
	if m := pullRequestURL.FindStringSubmatch(name); m != nil {
		repository, number = m[1], m[2]
	}
	var head string
	var err error
	if n, numErr := strconv.ParseUint(number, 10, 31); numErr == nil {
		var into string
		if head, into, err = fetchPullRequest(ctx, project, repository, strconv.FormatUint(n, 10), branch); into != "" {
			bases = append(bases, into)
		}
	} else {
		head, err = findBranch(ctx, project, name)
	}
	if err != nil {
		return workspaces.Work{}, err
	}
	args := []string{"merge-base", head}
	for _, base := range bases {
		if commit, err := commitOf(ctx, project, base); err != nil {
			return workspaces.Work{}, err
		} else if commit != "" {
			args = append(args, commit)
		}
	}
	if len(args) == 2 {
		return workspaces.Work{}, fmt.Errorf("the project has no branch %s to compare %s with", branch, name)
	}
	// With more than one, Git takes the point nearest to the work.
	out, err := run(ctx, project, nil, args...)
	if exitCode(err) == 1 {
		return workspaces.Work{}, fmt.Errorf("%s and %s have no commit in common", name, branch)
	}
	if err != nil {
		return workspaces.Work{}, err
	}
	start := strings.TrimSpace(string(out))
	if start == head {
		return workspaces.Work{}, fmt.Errorf("%s has no changes that %s does not have", name, branch)
	}
	return workspaces.Work{Start: start, Head: head}, nil
}

// commitOf returns the commit that rev names, or nothing if there is none.
func commitOf(ctx context.Context, project, rev string) (string, error) {
	out, err := run(ctx, project, nil, "rev-parse", "--quiet", "--verify", "--end-of-options", rev+"^{commit}")
	if exitCode(err) == 1 {
		return "", nil
	}
	return strings.TrimSpace(string(out)), err
}

func findBranch(ctx context.Context, project, name string) (string, error) {
	if _, err := run(ctx, project, nil, "check-ref-format", branchRef(name)); err != nil {
		return "", fmt.Errorf("%q is not a branch or a pull request", name)
	}
	for _, ref := range []string{branchRef(name), "refs/remotes/" + name, "refs/remotes/" + remoteName + "/" + name} {
		if commit, err := commitOf(ctx, project, ref); err != nil || commit != "" {
			return commit, err
		}
	}
	return "", fmt.Errorf("the project has no branch %s; to use one of the remote, run git fetch in the project first", name)
}

// fetchPullRequest brings the commits of a pull request, without a ref that
// names them, and returns its last one and the tip that it asks to go into.
func fetchPullRequest(ctx context.Context, project, repository, number, branch string) (head, into string, err error) {
	remote, err := run(ctx, project, nil, "remote", "get-url", remoteName)
	if err != nil {
		return "", "", fmt.Errorf("the project has no remote %s to read pull request #%s from", remoteName, number)
	}
	if address := strings.TrimSuffix(strings.TrimSpace(string(remote)), ".git"); repository != "" && !strings.HasSuffix(strings.ToLower(address), strings.ToLower(repository)) {
		return "", "", fmt.Errorf("pull request #%s belongs to %s, which is not the remote %s of the project", number, repository, remoteName)
	}
	env := remoteEnv()
	pull := "refs/pull/" + number
	out, err := run(ctx, project, env, "ls-remote", remoteName, pull+"/head", pull+"/merge", branchRef(branch))
	if err != nil {
		return "", "", fmt.Errorf("read pull request #%s: %w", number, err)
	}
	tips := make(map[string]string)
	for line := range strings.Lines(string(out)) {
		if commit, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			tips[ref] = commit
		}
	}
	if head = tips[pull+"/head"]; head == "" {
		return "", "", fmt.Errorf("the remote %s has no pull request #%s", remoteName, number)
	}
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", remoteName}
	for _, commit := range tips {
		args = append(args, commit)
	}
	if _, err := run(ctx, project, env, args...); err != nil {
		return "", "", fmt.Errorf("read pull request #%s: %w", number, err)
	}
	// GitHub keeps a trial merge: its first parent is the branch that the pull
	// request goes into, which may not be the one of the project.
	if merge := tips[pull+"/merge"]; merge != "" {
		if second, err := commitOf(ctx, project, merge+"^2"); err != nil {
			return "", "", err
		} else if second == head {
			into, err = commitOf(ctx, project, merge+"^1")
			return head, into, err
		}
	}
	return head, tips[branchRef(branch)], nil
}

// remoteEnv is the environment of the git commands that use the remote. Nobody
// is there to answer a question, and the agent of the user holds the keys.
func remoteEnv() []string {
	return []string{"GIT_TERMINAL_PROMPT=0", "SSH_AUTH_SOCK=" + os.Getenv("SSH_AUTH_SOCK")}
}

// CheckBranchName refuses what Git does not take as the name of a branch, and
// the short forms that stand for another one, such as @{-1}.
func (*Workspace) CheckBranchName(ctx context.Context, project, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	name, err := run(ctx, project, nil, "check-ref-format", "--branch", branch)
	if exitCode(err) > 0 || err == nil && strings.TrimSuffix(string(name), "\n") != branch {
		return fmt.Errorf("%q is not a branch name", branch)
	}
	return err
}

// PushNew makes a branch in the remote. Git compares and writes in one step: the
// empty lease lets the push go on only while the remote has no such branch.
func (w *Workspace) PushNew(ctx context.Context, project, branch, commit string) (created bool, err error) {
	// Git pushes to several addresses one after the other, so the first could get a
	// branch that the second refuses.
	addresses, err := run(ctx, project, nil, "remote", "get-url", "--push", "--all", remoteName)
	if err != nil {
		return false, fmt.Errorf("find where the remote %s pushes: %w", remoteName, err)
	}
	if strings.Count(string(addresses), "\n") > 1 {
		return false, fmt.Errorf("the remote %s pushes to more than one address", remoteName)
	}
	return w.push(ctx, project, branch, commit, "--force-with-lease="+branchRef(branch)+":")
}

// Push sends a commit to a branch of the remote, without force: a branch that
// has other commits stays as it is.
func (w *Workspace) Push(ctx context.Context, project, branch, commit string) (created bool, err error) {
	if _, err := run(ctx, project, nil, "check-ref-format", branchRef(branch)); err != nil {
		return false, fmt.Errorf("%q is not a branch name", branch)
	}
	return w.push(ctx, project, branch, commit)
}

// push sends a commit to a branch of the remote, with more options of Git.
func (w *Workspace) push(ctx context.Context, project, branch, commit string, options ...string) (created bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(w.PushTimeout, remoteTimeout))
	defer cancel()
	args := append([]string{"push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no"}, options...)
	out, err := run(ctx, project, remoteEnv(), append(args, remoteName, commit+":"+branchRef(branch))...)
	for line := range strings.Lines(string(out)) {
		// Git writes a flag, the refs and what happened: * is a new branch, and ! one
		// that stays as it is.
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) == 3 && fields[0] == "!" {
			err = fmt.Errorf("%s: %w", fields[2], err)
		}
		created = created || fields[0] == "*"
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return false, fmt.Errorf("push %s: the remote %s did not answer in time", branch, remoteName)
		}
		return false, fmt.Errorf("push %s to the remote %s: %w", branch, remoteName, err)
	}
	return created, nil
}
