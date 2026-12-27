//go:build linux || darwin

package workspaces

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// ProjectDoctor reports whether the checking process can use a project folder.
type ProjectDoctor struct {
	Project string
	Folder  string
	Status  string
	OK      bool
}

// DoctorProjects checks access to each configured project without changing files.
func DoctorProjects(ctx context.Context, projects map[string]workflows.Project) []ProjectDoctor {
	rows := make([]ProjectDoctor, 0, len(projects))
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		root := projects[name].Root
		status, ok := doctorProject(ctx, root, effectiveAccess)
		rows = append(rows, ProjectDoctor{Project: name, Folder: root, Status: status, OK: ok})
	}
	return rows
}

func effectiveAccess(path string, mode uint32) error {
	return unix.Faccessat(unix.AT_FDCWD, path, mode, unix.AT_EACCESS)
}

func doctorProject(ctx context.Context, root string, access func(string, uint32) error) (string, bool) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return "project check canceled", false
	}
	info, err := os.Stat(root)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "folder does not exist; restore it or update the project folder in the configuration", false
	case err != nil:
		return "cannot inspect folder; check its path and permissions", false
	case !info.IsDir():
		return "not a folder; update the project folder in the configuration", false
	case access(root, unix.R_OK|unix.X_OK) != nil:
		return "cannot read folder; check read and search permission for the user running the check", false
	case access(root, unix.W_OK|unix.X_OK) != nil:
		return "cannot write to folder; check write and search permission for the user running the check", false
	}

	// Let Git enter the folder after the supervisor starts its deadline.
	stdout := &process.Tail{Max: 8 << 10}
	result, gitErr := process.Run(ctx, process.Spec{
		Argv:    []string{"git", "--no-optional-locks", "-C", root, "rev-parse", "--show-toplevel"},
		Stdout:  stdout,
		Timeout: 3 * time.Second, TermGrace: 100 * time.Millisecond, KillWait: 500 * time.Millisecond,
	})
	gitErr = errors.Join(gitErr, result.Err())
	switch {
	case errors.Is(gitErr, context.DeadlineExceeded):
		return "Git check timed out; check whether the folder and its disk are reachable", false
	case errors.Is(gitErr, context.Canceled):
		return "Git check canceled", false
	case gitErr != nil:
		return "cannot check Git; install Git and check access to the folder", false
	case result.ExitCode() != 0 || !sameFolder(root, strings.TrimSuffix(stdout.String(), "\n")):
		return "not a readable Git working tree; restore the repository or update the project folder", false
	}
	return "ok", true
}

func sameFolder(first, second string) bool {
	if !filepath.IsAbs(second) {
		return false
	}
	firstPath, firstErr := filepath.EvalSymlinks(first)
	secondPath, secondErr := filepath.EvalSymlinks(second)
	return firstErr == nil && secondErr == nil && filepath.Clean(firstPath) == filepath.Clean(secondPath)
}
