package repository_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client/repository"
)

func TestRootIncludesGitStderr(t *testing.T) {
	t.Parallel()
	_, err := repository.Root(t.Context(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("err = %v, want git's own message", err)
	}
}

func TestDetectCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"go", []string{"go.mod"}, []string{"go", "test", "./..."}},
		{"node", []string{"package.json"}, []string{"npm", "test"}},
		{"uv", []string{"pyproject.toml", "uv.lock"}, []string{"uv", "run", "pytest"}},
		{"pyproject", []string{"pyproject.toml"}, []string{"pytest"}},
		{"pytest.ini", []string{"pytest.ini"}, []string{"pytest"}},
		{"cargo", []string{"Cargo.toml"}, []string{"cargo", "test"}},
		{"go wins", []string{"package.json", "go.mod"}, []string{"go", "test", "./..."}},
		{"unknown", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, f := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := repository.DetectCheck(dir); !slices.Equal(got, tt.want) {
				t.Fatalf("DetectCheck = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDetectSetup(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"npm lock", map[string]string{"package.json": "{}", "package-lock.json": ""}, "npm ci"},
		{"pnpm lock", map[string]string{"package.json": "{}", "pnpm-lock.yaml": ""}, "pnpm install --frozen-lockfile"},
		{"uv lock", map[string]string{"pyproject.toml": "", "uv.lock": ""}, "uv sync --locked"},
		{"node without a lock", map[string]string{"package.json": `{"devDependencies":{"vite":"7"}}`}, "npm install --no-package-lock"},
		{"node without dependencies", map[string]string{"package.json": `{"name":"x"}`}, ""},
		{"broken package.json", map[string]string{"package.json": `{`}, ""},
		{"go", map[string]string{"go.mod": ""}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, data := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := strings.Join(repository.DetectSetup(dir), " "); got != tt.want {
				t.Fatalf("DetectSetup = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProjectID(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/work/my repo": "my-repo", "/work/api": "api", "/work/_x_": "x", "/": "project", "/w/001": "project-001", "/w/Yes": "project-Yes",
	} {
		if got := repository.ProjectID(in); got != want {
			t.Errorf("ProjectID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRootKeepsTheDirectoryName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"trailing space ", "-leading dash", "caf\u00e9 \"quoted\" 'name'"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir = filepath.Join(dir, name)
			if err = os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput()
			if err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			got, err := repository.Root(t.Context(), dir)
			if err != nil || got != dir {
				t.Fatalf("Root = %q, %v, want %q", got, err, dir)
			}
		})
	}
}
