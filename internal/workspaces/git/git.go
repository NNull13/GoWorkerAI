//go:build unix

// Package git implements workspaces.Workspace with Git worktrees.
package git

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

var _ workspaces.Workspace = (*Workspace)(nil)

const (
	maxEvidence = 4 << 20
	gitTimeout  = 30 * time.Second
	// termGrace is how long git may take to exit after SIGTERM before its
	// process group is killed.
	termGrace = 5 * time.Second
)

// Workspace manages detached Git worktrees and captures diff evidence.
type Workspace struct{}

// New returns a Git-backed workspace adapter.
func New() *Workspace { return &Workspace{} }

// Ensure adds a detached worktree at path from branch, or from the project's
// HEAD when branch is empty.
func (*Workspace) Ensure(ctx context.Context, project, path, branch string) (string, error) {
	if _, err := os.Stat(path); err == nil {
		return "", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if branch == "" {
		// A detached HEAD has no branch: symbolic-ref then exits with status 1.
		head, err := run(ctx, project, "", "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil && exitCode(err) != 1 {
			return "", err
		}
		branch = strings.TrimSpace(string(head))
	}
	start := "HEAD"
	if branch != "" {
		start = branchRef(branch)
	}
	return branch, addWorktree(ctx, project, path, start)
}

// addWorktree adds a detached worktree of the commit start names.
func addWorktree(ctx context.Context, project, path, start string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, err := run(ctx, project, "", "worktree", "add", "--detach", path, start)
	if err == nil {
		return nil
	}
	// An archived state directory leaves a registration whose path is gone.
	// Prune drops only missing, unlocked registrations, never an existing
	// worktree, and the add is retried once whatever git reported.
	if _, pruneErr := run(ctx, project, "", "worktree", "prune"); pruneErr != nil {
		return fmt.Errorf("prune stale worktrees: %w", errors.Join(pruneErr, err))
	}
	_, err = run(ctx, project, "", "worktree", "add", "--detach", path, start)
	return err
}

// Remove force-removes the worktree at path.
func (*Workspace) Remove(ctx context.Context, project, path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, err := run(ctx, project, "", "worktree", "remove", "--force", path)
	return err
}

// Base returns the recorded base commit, recording HEAD first when first is true.
func (*Workspace) Base(ctx context.Context, path, artifacts string, first bool) (string, error) {
	file := filepath.Join(artifacts, "base")
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) && first {
		ctx, cancel := context.WithTimeout(ctx, gitTimeout)
		defer cancel()
		if data, err = run(ctx, path, "", "rev-parse", "HEAD"); err == nil {
			if err = os.MkdirAll(artifacts, 0o700); err == nil {
				err = writeAtomic(file, data)
			}
		}
	}
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(string(data))
	if raw, err := hex.DecodeString(base); err != nil || (len(raw) != 20 && len(raw) != 32) {
		return "", errors.New("invalid workspace base commit")
	}
	return base, nil
}

// Evidence returns the patch from base to the workspace, untracked files included.
func (*Workspace) Evidence(ctx context.Context, path, artifacts, base string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	index, cleanup, err := workspaceIndex(ctx, path, artifacts, base)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return run(ctx, path, index, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", base, "--", ".", ":(exclude).agents/skills", ":(exclude).agents/skills/**")
}

// ChangedPaths lists paths that differ from base using the evidence index.
// It returns an error if ignored files could make the inventory incomplete.
func (*Workspace) ChangedPaths(ctx context.Context, path, artifacts, base string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	// Tests can read ignored files such as go.work, generated sources, or
	// fixtures. Keeping them out of the evidence index must not hide them here.
	ignored, err := run(ctx, path, "", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	if len(ignored) != 0 {
		return nil, errors.New("workspace contains ignored files")
	}
	index, cleanup, err := workspaceIndex(ctx, path, artifacts, base)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	paths, err := changedPaths(ctx, path, index, base)
	if err != nil {
		return nil, err
	}
	// The evidence index reflects files on disk. Also consider staged changes
	// whose working copies have since been edited back to their base versions.
	staged, err := changedPaths(ctx, path, "", base)
	if err != nil {
		return nil, err
	}
	paths = append(paths, staged...)
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func changedPaths(ctx context.Context, path, index, base string) ([]string, error) {
	args := []string{"-z", "--no-renames", base, "--", ".", ":(exclude).agents/skills", ":(exclude).agents/skills/**"}
	names, err := run(ctx, path, index, append([]string{"diff", "--cached", "--name-only"}, args...)...)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	// Check both sides so a deleted symlink or a file that replaced one
	// cannot be mistaken for an ordinary Go source change.
	modes, err := run(ctx, path, index, append([]string{"diff", "--cached", "--raw"}, args...)...)
	if err != nil {
		return nil, err
	}
	records := strings.Split(strings.TrimSuffix(string(modes), "\x00"), "\x00")
	paths := strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00")
	if len(records) != 2*len(paths) {
		return nil, errors.New("incomplete Git change metadata")
	}
	for i, name := range paths {
		fields := strings.Fields(records[2*i])
		if len(fields) != 5 || records[2*i+1] != name ||
			!regularGitMode(strings.TrimPrefix(fields[0], ":")) || !regularGitMode(fields[1]) {
			return nil, errors.New("workspace contains a non-regular change")
		}
	}
	return paths, nil
}

func regularGitMode(mode string) bool {
	return mode == "000000" || mode == "100644" || mode == "100755"
}

// Deliver commits the same content staged for evidence and creates a local branch.
func (*Workspace) Deliver(ctx context.Context, project, path, artifacts, base, branch, message string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	name, err := run(ctx, project, "", "check-ref-format", "--branch", branch)
	if err != nil {
		return "", err
	}
	if strings.TrimSuffix(string(name), "\n") != branch {
		return "", fmt.Errorf("expected a literal branch name: %q", branch)
	}
	index, cleanup, err := workspaceIndex(ctx, path, artifacts, base)
	if err != nil {
		return "", err
	}
	defer cleanup()
	tree, err := run(ctx, path, index, "write-tree")
	if err != nil {
		return "", err
	}
	baseTree, err := run(ctx, path, index, "rev-parse", base+"^{tree}")
	if err != nil {
		return "", err
	}
	if bytes.Equal(tree, baseTree) {
		return "", workspaces.ErrNoChanges
	}
	id, err := commitTree(ctx, project, strings.TrimSpace(string(tree)), message, base)
	if err != nil {
		return "", err
	}
	// An empty old value makes concurrent branch creation fail without moving the ref.
	if _, err := run(ctx, project, "", "update-ref", "--no-deref", "refs/heads/"+branch, id, ""); err != nil {
		return "", err
	}
	return id, nil
}

// commitTree commits tree with the project's Git identity, or the service
// identity when the project configures none.
func commitTree(ctx context.Context, project, tree, message string, parents ...string) (string, error) {
	// The project's identity counts only when both fields are configured.
	configured := true
	for _, key := range []string{"user.name", "user.email"} {
		value, err := run(ctx, project, "", "config", "--get", key)
		if err != nil && exitCode(err) != 1 {
			return "", err
		}
		if strings.TrimSpace(string(value)) == "" {
			configured = false
		}
	}
	args := []string{"commit-tree", tree, "--no-gpg-sign", "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	commit, err := runGit(ctx, project, "", !configured, args...)
	return strings.TrimSpace(string(commit)), err
}

// RecoverCommit records the current workspace tree on a new branch using the
// project's configured Git identity, without changing either checkout's index.
func (*Workspace) RecoverCommit(ctx context.Context, project, path, artifacts, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	name, err := run(ctx, project, "", "check-ref-format", "--branch", branch)
	if err != nil {
		return "", err
	}
	if strings.TrimSuffix(string(name), "\n") != branch {
		return "", fmt.Errorf("expected a literal branch name: %q", branch)
	}
	head, err := run(ctx, path, "", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(string(head))
	index, cleanup, err := workspaceIndex(ctx, path, artifacts, base)
	if err != nil {
		return "", err
	}
	defer cleanup()
	tree, err := run(ctx, path, index, "write-tree")
	if err != nil {
		return "", err
	}
	commit, err := runGit(ctx, project, "", false, "commit-tree", strings.TrimSpace(string(tree)), "-p", base,
		"--no-gpg-sign", "-m", "goworker: recover "+strings.TrimPrefix(branch, "goworker/"))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(commit))
	if _, err := run(ctx, project, "", "update-ref", "--no-deref", "refs/heads/"+branch, id, ""); err != nil {
		return "", err
	}
	return id, nil
}

// HasChanges reports tracked and untracked changes in the workspace.
func (*Workspace) HasChanges(ctx context.Context, path string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	status, err := run(ctx, path, "", "status", "--porcelain=v1", "--untracked-files=normal")
	return len(status) != 0, err
}

func workspaceIndex(ctx context.Context, path, artifacts, base string) (string, func(), error) {
	dir, err := os.MkdirTemp(artifacts, ".git-index-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	index := filepath.Join(dir, "index")
	// A shared staging path keeps the evidence and delivery Git trees consistent.
	if _, err := run(ctx, path, index, "read-tree", base); err != nil {
		cleanup()
		return "", nil, err
	}
	if _, err := run(ctx, path, index, "add", "--all", "--", "."); err != nil {
		cleanup()
		return "", nil, err
	}
	// Restore the skill path in the temporary index even if it was tracked or
	// the worktree exclude configuration changed during the agent run.
	if _, err := run(ctx, path, index, "reset", "-q", base, "--", ".agents/skills"); err != nil {
		cleanup()
		return "", nil, err
	}
	return index, cleanup, nil
}

// boundedBuffer keeps at most maxEvidence bytes. It wraps the buffer in a
// field so io.Copy cannot bypass Write through a promoted ReadFrom.
type boundedBuffer struct {
	buf      bytes.Buffer
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	limit := min(maxEvidence-b.buf.Len(), len(p))
	if limit < len(p) {
		b.exceeded = true
	}
	_, _ = b.buf.Write(p[:limit])
	return len(p), nil
}

// run executes git in dir with the process package's allowlisted environment
// (so hooks never see the daemon's secrets or ambient GIT_* variables) and an
// optional independent index, returning bounded stdout, also on failure. Git
// leads its own process group: on cancellation or timeout the group gets
// SIGTERM, then SIGKILL after termGrace, and stragglers are killed once git
// exits.
func run(ctx context.Context, dir, index string, args ...string) ([]byte, error) {
	return runGit(ctx, dir, index, true, args...)
}

func runGit(ctx context.Context, dir, index string, serviceIdentity bool, args ...string) ([]byte, error) {
	var stdout, stderr boundedBuffer
	gitArgs := args
	if args[0] == "update-ref" || args[0] == "merge" {
		// Ref transactions and merges can trigger repository hooks.
		gitArgs = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	cmd.Dir = dir
	cmd.Env = process.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	if args[0] == "commit-tree" && serviceIdentity {
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=goworker", "GIT_AUTHOR_EMAIL=goworker@localhost",
			"GIT_COMMITTER_NAME=goworker", "GIT_COMMITTER_EMAIL=goworker@localhost")
	}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = termGrace
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	pgid := cmd.Process.Pid
	err := cmd.Wait()
	// Sweep group members (for example background hook children) that outlived git.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	if err != nil {
		// Some commands report their result with a non-zero exit status.
		return stdout.buf.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.buf.String()))
	}
	if stdout.exceeded {
		return nil, errors.New("git evidence exceeds capture limit")
	}
	return stdout.buf.Bytes(), nil
}

// exitCode returns the exit status err reports, or -1 when git did not exit
// on its own.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func writeAtomic(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".artifact-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
