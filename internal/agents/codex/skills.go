//go:build unix

package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

// installSkills copies the step's skills into its workspace and returns the
// function that removes them. Workspaces and evidence ignore .agents/skills, so
// the copies never count as the task's work. The agent can change its workspace
// before they are removed, so that never follows a link out of it.
func installSkills(step agents.Step) (func() error, error) {
	for _, item := range step.Skills {
		if err := skills.Validate(item); err != nil {
			return nil, err
		}
	}
	// Both are relative to the workspace.
	var created []string
	var createdDirs []string
	cleanup := func() error {
		if len(created)+len(createdDirs) == 0 {
			return nil
		}
		root, result := os.OpenRoot(step.Workspace)
		if result != nil {
			return result
		}
		defer func() { _ = root.Close() }()
		for _, path := range created {
			result = errors.Join(result, root.RemoveAll(path))
		}
		for _, createdDir := range slices.Backward(createdDirs) {
			if e := root.Remove(createdDir); e != nil && !errors.Is(e, os.ErrNotExist) && !errors.Is(e, syscall.ENOTEMPTY) {
				result = errors.Join(result, e)
			}
		}
		return result
	}
	fail := func(err error) (func() error, error) { return nil, errors.Join(err, cleanup()) }
	folder, parent := "", step.Workspace
	for _, component := range []string{".agents", "skills"} {
		folder, parent = filepath.Join(folder, component), filepath.Join(parent, component)
		info, statErr := os.Lstat(parent)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := os.Mkdir(parent, 0700); err != nil {
				return fail(err)
			}
			createdDirs = append(createdDirs, folder)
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
		created = append(created, filepath.Join(folder, item.Name))
	}
	if e := agents.InstallSkills(parent, step.Skills); e != nil {
		return fail(e)
	}
	return cleanup, nil
}
