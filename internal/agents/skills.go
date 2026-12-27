package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

// InstallSkills writes skills into a new private directory tree below dir.
func InstallSkills(dir string, values []skills.Skill) error {
	for _, s := range values {
		if err := skills.Validate(s); err != nil {
			return fmt.Errorf("skill %s: %w", s.Name, err)
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, s := range values {
		if err := root.Mkdir(s.Name, 0700); err != nil {
			return fmt.Errorf("create skill %s: %w", s.Name, err)
		}
		for _, f := range s.Files {
			path := filepath.Join(s.Name, f.Path)
			if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			out, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, writeErr := out.Write(f.Data)
			closeErr := out.Close()
			if writeErr != nil {
				return writeErr
			}
			if closeErr != nil {
				return closeErr
			}
		}
	}
	return nil
}

// SkillsDir creates a private temporary directory beside the attempt log, outside the workspace.
func SkillsDir(logPath, workspace string) (string, error) {
	if logPath == "" {
		return "", errors.New("skills require an attempt log path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(logPath))
	if err != nil {
		return "", err
	}
	work, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(work, parent)
	if err != nil {
		return "", err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", errors.New("attempt directory is inside workspace")
	}
	return os.MkdirTemp(parent, ".skills-")
}
