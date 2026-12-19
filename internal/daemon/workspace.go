package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/runner"
)

func ensureWorkspace(ctx context.Context, project, workspace string) error {
	if _, err := os.Stat(workspace); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0o700); err != nil {
		return err
	}
	return runGit(ctx, project, "worktree", "add", "--detach", workspace, "HEAD")
}

func removeWorkspace(ctx context.Context, project, workspace string) error {
	if _, err := os.Stat(workspace); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return runGit(ctx, project, "worktree", "remove", "--force", workspace)
}

func runGit(ctx context.Context, dir string, args ...string) error {
	result, err := runner.Run(ctx, runner.Spec{
		Adapter: "command", Argv: append([]string{"git"}, args...),
		Workspace: dir, Timeout: 30 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git %s failed (exit %d): %s", args[0], result.ExitCode, result.Output)
	}
	return nil
}
