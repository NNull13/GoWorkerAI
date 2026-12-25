// Package repository reads what GoWorkerAI needs to know about a local Git
// repository before it is added as a project. goworker init and the desktop
// app share it, so both propose the same project.
package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Language is a kind of project that GoWorkerAI has commands for.
type Language struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Setup installs the dependencies, which a new checkout does not have; empty
	// when the project needs no such command.
	Setup []string `json:"setup,omitempty"`
	// Check runs the tests.
	Check []string `json:"check"`
}

// Languages returns every language with its usual commands for the repository
// at root, and the ID of the first one whose marker file is there, or "".
func Languages(root string) (languages []Language, detected string) {
	languages = []Language{
		{ID: "go", Name: "Go", Check: []string{"go", "test", "./..."}},
		javaScript(root),
		python(root),
		{ID: "rust", Name: "Rust", Check: []string{"cargo", "test"}},
	}
	for _, marker := range []struct{ file, language string }{
		{"go.mod", "go"}, {"package.json", "javascript"},
		{"uv.lock", "python"}, {"pyproject.toml", "python"}, {"pytest.ini", "python"}, {"Cargo.toml", "rust"},
	} {
		if has(root, marker.file) {
			return languages, marker.language
		}
	}
	return languages, ""
}

// DetectLanguage returns the language of the repository at root, or a zero
// Language when no marker file tells which one it is.
func DetectLanguage(root string) Language {
	languages, detected := Languages(root)
	for _, language := range languages {
		if language.ID == detected {
			return language
		}
	}
	return Language{}
}

// javaScript picks the commands of the tool whose lock file is there. Each one
// installs exactly what the lock file says and leaves it as it is.
func javaScript(root string) Language {
	l := Language{ID: "javascript", Name: "JavaScript / TypeScript", Check: []string{"npm", "test"}}
	switch {
	case has(root, "package-lock.json"), has(root, "npm-shrinkwrap.json"):
		l.Setup = []string{"npm", "ci"}
	case has(root, "pnpm-lock.yaml"):
		l.Setup, l.Check = []string{"pnpm", "install", "--frozen-lockfile"}, []string{"pnpm", "test"}
	case has(root, "yarn.lock"):
		l.Setup, l.Check = []string{"yarn", "install", "--frozen-lockfile"}, []string{"yarn", "test"}
	case has(root, "bun.lock"):
		l.Setup, l.Check = []string{"bun", "install", "--frozen-lockfile"}, []string{"bun", "run", "test"}
	case hasPackages(root):
		// A new lock file would count as work of the task.
		l.Setup = []string{"npm", "install", "--no-package-lock"}
	}
	return l
}

func python(root string) Language {
	l := Language{ID: "python", Name: "Python", Check: []string{"pytest"}}
	if has(root, "uv.lock") {
		l.Setup, l.Check = []string{"uv", "sync", "--locked"}, []string{"uv", "run", "pytest"}
	}
	return l
}

// hasPackages reports whether package.json names dependencies.
func hasPackages(root string) bool {
	var manifest struct {
		Dependencies    map[string]any `json:"dependencies"`
		DevDependencies map[string]any `json:"devDependencies"`
	}
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	return err == nil && json.Unmarshal(data, &manifest) == nil && len(manifest.Dependencies)+len(manifest.DevDependencies) > 0
}

func has(root, file string) bool {
	_, err := os.Stat(filepath.Join(root, file))
	return err == nil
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
