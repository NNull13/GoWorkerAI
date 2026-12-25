package repository_test

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestDetectLanguage(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name                       string
		files                      map[string]string
		language, wantSetup, check string
	}{
		{"go", map[string]string{"go.mod": ""}, "go", "", "go test ./..."},
		{"go comes first", map[string]string{"package.json": "{}", "package-lock.json": "", "go.mod": ""}, "go", "", "go test ./..."},
		{"npm lock", map[string]string{"package.json": "{}", "package-lock.json": ""}, "javascript", "npm ci", "npm test"},
		{"pnpm lock", map[string]string{"package.json": "{}", "pnpm-lock.yaml": ""}, "javascript", "pnpm install --frozen-lockfile", "pnpm test"},
		{"yarn lock", map[string]string{"package.json": "{}", "yarn.lock": ""}, "javascript", "yarn install --frozen-lockfile", "yarn test"},
		{"bun lock", map[string]string{"package.json": "{}", "bun.lock": ""}, "javascript", "bun install --frozen-lockfile", "bun run test"},
		{"no lock", map[string]string{"package.json": `{"devDependencies":{"vite":"7"}}`}, "javascript", "npm install --no-package-lock", "npm test"},
		{"no dependencies", map[string]string{"package.json": `{"name":"x"}`}, "javascript", "", "npm test"},
		{"broken package.json", map[string]string{"package.json": `{`}, "javascript", "", "npm test"},
		{"uv lock", map[string]string{"pyproject.toml": "", "uv.lock": ""}, "python", "uv sync --locked", "uv run pytest"},
		{"pyproject", map[string]string{"pyproject.toml": ""}, "python", "", "pytest"},
		{"pytest.ini", map[string]string{"pytest.ini": ""}, "python", "", "pytest"},
		{"cargo", map[string]string{"Cargo.toml": ""}, "rust", "", "cargo test"},
		{"unknown", nil, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, data := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := repository.DetectLanguage(dir)
			if setup, check := strings.Join(got.Setup, " "), strings.Join(got.Check, " "); got.ID != tt.language || setup != tt.wantSetup || check != tt.check {
				t.Fatalf("DetectLanguage = %q, setup %q, check %q; want %q, %q, %q", got.ID, setup, check, tt.language, tt.wantSetup, tt.check)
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
