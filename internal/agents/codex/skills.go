//go:build unix

package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/skills"
)

// installSkills keeps generated files out of status while preserving configured excludes.
func installSkills(ctx context.Context, step agents.Step) (func() error, error) {
	for _, item := range step.Skills {
		if err := skills.Validate(item); err != nil {
			return nil, err
		}
	}
	dir, err := skills.AttemptDir(step.LogPath, step.Workspace)
	if err != nil {
		return nil, err
	}
	var created []string
	var createdDirs []string
	var restore func() error
	cleanup := func() error {
		var result error
		for _, path := range created {
			result = errors.Join(result, os.RemoveAll(path))
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			if e := os.Remove(createdDirs[i]); e != nil && !errors.Is(e, os.ErrNotExist) && !errors.Is(e, syscall.ENOTEMPTY) {
				result = errors.Join(result, e)
			}
		}
		if restore != nil {
			result = errors.Join(result, restore())
		}
		result = errors.Join(result, os.RemoveAll(dir))
		return result
	}
	fail := func(err error) (func() error, error) { return nil, errors.Join(err, cleanup()) }
	parent := step.Workspace
	for _, component := range []string{".agents", "skills"} {
		parent = filepath.Join(parent, component)
		info, statErr := os.Lstat(parent)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := os.Mkdir(parent, 0700); err != nil {
				return fail(err)
			}
			createdDirs = append(createdDirs, parent)
		} else if statErr != nil {
			return fail(statErr)
		} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fail(fmt.Errorf("codex: %s is not a directory", component))
		}
	}
	// Never overwrite a skill supplied by the repository or the operator.
	names := map[string]bool{}
	for _, item := range step.Skills {
		path := filepath.Join(parent, item.Name)
		if names[item.Name] {
			return fail(fmt.Errorf("duplicate skill %s", item.Name))
		}
		names[item.Name] = true
		if _, e := os.Lstat(path); e == nil {
			return fail(fmt.Errorf("skill %s already exists", item.Name))
		} else if !errors.Is(e, os.ErrNotExist) {
			return fail(e)
		}
		created = append(created, path)
	}
	run := func(ctx context.Context, args ...string) (string, int, error) {
		var stdout, stderr bytes.Buffer
		out, runErr := process.Run(ctx, process.Spec{Argv: append([]string{"git"}, args...), Dir: step.Workspace, Timeout: 30 * time.Second, Stdout: &stdout, Stderr: &stderr})
		if runErr != nil {
			return "", -1, runErr
		}
		if out.Err() != nil {
			return "", out.ExitCode(), out.Err()
		}
		return strings.TrimSpace(stdout.String()), out.ExitCode(), nil
	}
	gitFailure := func(action string, err error, code int) error {
		if err != nil {
			return fmt.Errorf("%s: %w (exit %d)", action, err, code)
		}
		return fmt.Errorf("%s: exit %d", action, code)
	}
	// Git reads config.worktree only when this repository extension is enabled.
	enabled, code, e := run(ctx, "config", "--local", "--bool", "--get", "extensions.worktreeConfig")
	if e != nil || (code != 0 && code != 1) {
		return fail(gitFailure("read worktree configuration", e, code))
	}
	if enabled != "true" {
		_, code, e = run(ctx, "config", "--local", "extensions.worktreeConfig", "true")
		if e != nil || code != 0 {
			return fail(gitFailure("enable worktree configuration", e, code))
		}
	}
	prior, code, e := run(ctx, "config", "--worktree", "--get", "core.excludesFile")
	if e != nil || (code != 0 && code != 1) {
		return fail(gitFailure("read worktree excludes", e, code))
	}
	hadPrior := code == 0
	effective, code, e := run(ctx, "config", "--path", "--get", "core.excludesFile")
	if e != nil || (code != 0 && code != 1) {
		return fail(gitFailure("read excludes", e, code))
	}
	if code == 1 {
		effective = filepath.Join(os.Getenv("HOME"), ".config", "git", "ignore")
	}
	if !filepath.IsAbs(effective) {
		effective = filepath.Join(step.Workspace, effective)
	}
	patterns, e := os.ReadFile(effective)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return fail(e)
	}
	exclude := filepath.Join(dir, "excludes")
	patterns = append(patterns, "\n/.agents/skills/\n"...)
	if e := os.WriteFile(exclude, patterns, 0600); e != nil {
		return fail(e)
	}
	_, code, e = run(ctx, "config", "--worktree", "core.excludesFile", exclude)
	if e != nil || code != 0 {
		return fail(gitFailure("set worktree excludes", e, code))
	}
	restore = func() error {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		args := []string{"config", "--worktree", "--unset-all", "core.excludesFile"}
		if hadPrior {
			args = []string{"config", "--worktree", "core.excludesFile", prior}
		}
		_, code, err := run(cleanupCtx, args...)
		if err != nil || code != 0 {
			return gitFailure("restore worktree excludes", err, code)
		}
		return nil
	}
	if e := skills.Install(parent, step.Skills); e != nil {
		return fail(e)
	}
	return cleanup, nil
}
