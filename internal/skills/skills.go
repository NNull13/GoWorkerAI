// Package skills validates materialized agent skills.
package skills

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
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
