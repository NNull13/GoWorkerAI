// Package repository reads what GoWorkerAI needs to know about a local Git
// repository before it is added as a project. goworker init and the desktop
// app share it, so both propose the same project.
package repository

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// checkDetector maps a marker file at the repository root to a check command.
type checkDetector struct {
	marker string
	argv   []string
}

// checkDetectors lists the markers in priority order.
var checkDetectors = []checkDetector{
	{"go.mod", []string{"go", "test", "./..."}},
	{"package.json", []string{"npm", "test"}},
	{"pyproject.toml", []string{"pytest"}},
	{"pytest.ini", []string{"pytest"}},
	{"Cargo.toml", []string{"cargo", "test"}},
}

// DetectCheck returns the check command for the repository at root, or nil
// when no marker file tells which one it is.
func DetectCheck(root string) []string {
	for _, d := range checkDetectors {
		if _, err := os.Stat(filepath.Join(root, d.marker)); err == nil {
			return d.argv
		}
	}
	return nil
}

// Root returns the top-level directory of the Git repository containing dir.
// It distinguishes a missing directory from a directory outside a repository
// and keeps Git's own explanation, such as a safe.directory refusal.
func Root(ctx context.Context, dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("%s is not inside a Git repository (run git init first): %s", dir, detail)
	}
	// Only the line break is Git's: a directory name may end in a space.
	root := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("git reported a non-absolute root %q", root)
	}
	return root, nil
}

var yamlWords = map[string]bool{"true": true, "false": true, "yes": true, "no": true, "on": true, "off": true, "y": true, "n": true, "null": true}

var invalidIDChars = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// ProjectID derives a stable manifest project ID from the repository directory name.
func ProjectID(root string) string {
	id := strings.Trim(invalidIDChars.ReplaceAllString(filepath.Base(root), "-"), "-_.")
	if id == "" {
		return "project"
	}
	// YAML would read a bare numeric or boolean-like key as a non-string.
	if id[0] >= '0' && id[0] <= '9' || yamlWords[strings.ToLower(id)] {
		id = "project-" + id
	}
	if len(id) > 64 {
		id = id[:64]
	}
	return id
}
