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

// Ensure adds a detached worktree at path from the project's HEAD.
func (*Workspace) Ensure(ctx context.Context, project, path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, err := run(ctx, project, "", "worktree", "add", "--detach", path, "HEAD")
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
		if data, err = run(ctx, path, "", "rev-parse", "HEAD"); err == nil {
			err = writeAtomic(file, data)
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
	dir, err := os.MkdirTemp(artifacts, ".git-index-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	// An independent index includes new files without staging changes in the worktree.
	if _, err := run(ctx, path, index, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := run(ctx, path, index, "add", "--all", "--"); err != nil {
		return nil, err
	}
	return run(ctx, path, index, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", base, "--")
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
// optional independent index, returning bounded stdout. Git leads its own
// process group: on cancellation or timeout the group gets SIGTERM, then
// SIGKILL after termGrace, and stragglers are killed once git exits.
func run(ctx context.Context, dir, index string, args ...string) ([]byte, error) {
	var stdout, stderr boundedBuffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = process.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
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
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.buf.String()))
	}
	if stdout.exceeded {
		return nil, errors.New("Git evidence exceeds capture limit")
	}
	return stdout.buf.Bytes(), nil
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
