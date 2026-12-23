// Package skills validates and installs materialized agent skills.
package skills

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Limits of one skill.
const (
	MaxFiles = 64
	MaxBytes = 256 << 10
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// File is a file's relative path and materialized content.
type File struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// Skill is a validated, self-contained skill.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Files       []File `json:"files"`
}

// Parse extracts the required metadata from SKILL.md front matter.
func Parse(data []byte) (name, description string, err error) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(data, []byte("---\n")) {
		return "", "", errors.New("missing YAML front matter")
	}
	end := bytes.Index(data[4:], []byte("\n---\n"))
	if end < 0 && bytes.HasSuffix(data, []byte("\n---")) {
		end = len(data) - 4 - len("\n---")
	}
	if end < 0 {
		return "", "", errors.New("missing front matter closing delimiter")
	}
	var metadata struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal(data[4:4+end], &metadata); err != nil {
		return "", "", fmt.Errorf("parse front matter: %w", err)
	}
	if !namePattern.MatchString(metadata.Name) {
		return "", "", fmt.Errorf("invalid skill name %q", metadata.Name)
	}
	if !utf8.ValidString(metadata.Description) || len([]rune(metadata.Description)) < 1 || len([]rune(metadata.Description)) > 1024 || strings.TrimSpace(metadata.Description) == "" {
		return "", "", errors.New("invalid skill description")
	}
	return metadata.Name, metadata.Description, nil
}

// Validate checks a materialized skill, including file limits and metadata.
func Validate(s Skill) error {
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("invalid skill name %q", s.Name)
	}
	if len(s.Files) > MaxFiles {
		return errors.New("invalid file count")
	}
	seen := map[string]bool{}
	size := 0
	found := false
	for _, f := range s.Files {
		if f.Path == "." || !filepath.IsLocal(f.Path) || strings.Contains(f.Path, "\\") || strings.Contains("/"+f.Path+"/", "/../") || filepath.Clean(f.Path) != f.Path {
			return fmt.Errorf("invalid skill path %q", f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("duplicate skill path %q", f.Path)
		}
		seen[f.Path] = true
		size += len(f.Data)
		if size > MaxBytes {
			return errors.New("skill exceeds size limit")
		}
		if f.Path == "SKILL.md" {
			name, description, err := Parse(f.Data)
			if err != nil {
				return err
			}
			if name != s.Name || description != s.Description {
				return errors.New("skill metadata does not match")
			}
			found = true
		}
	}
	if !found {
		return errors.New("missing SKILL.md")
	}
	return nil
}

// Install writes skills into a new private directory tree below dir.
func Install(dir string, values []Skill) error {
	for _, s := range values {
		if err := Validate(s); err != nil {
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

// AttemptDir creates a private temporary directory beside the attempt log, outside the workspace.
func AttemptDir(logPath, workspace string) (string, error) {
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
