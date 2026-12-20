package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/internal/config"
)

func TestDoctorResolvesCodexExecutable(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = --version ] || exit 1\nprintf '%s\\n' 'codex-cli 9.9.9'\n"
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		path    string
		binding map[string]string
	}{
		{name: "PATH", path: filepath.Dir(executable)},
		{name: "absolute path", path: t.TempDir(), binding: map[string]string{agents.Codex: executable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			root := t.TempDir()
			manifest, err := (config.Config{
				APIVersion:  config.APIVersion,
				Executables: tc.binding,
				Projects:    map[string]config.Project{"repo": {Root: root}},
				Profiles:    map[string]config.Profile{"agent": {Adapter: agents.Codex}},
				Workflows: map[string]config.Workflow{"demo": {
					Projects: []string{"repo"},
					Steps:    []config.Step{{ID: "agent", Type: config.StepAgent, Profile: "agent"}},
				}},
			}).Canonical(manifestAdapters())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "config.json")
			if err := os.WriteFile(path, manifest, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Doctor asks only the entry that has a Version. A fake profile must pass
// with no codex anywhere on PATH.
func TestDoctorSkipsAdaptersWithoutVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	manifest, err := (config.Config{
		APIVersion: config.APIVersion,
		Projects:   map[string]config.Project{"repo": {Root: root}},
		Profiles:   map[string]config.Profile{"agent": {Adapter: agents.Fake}},
		Workflows: map[string]config.Workflow{"demo": {
			Projects: []string{"repo"},
			Steps:    []config.Step{{ID: "agent", Type: config.StepAgent, Profile: "agent"}},
		}},
	}).Canonical(manifestAdapters())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorReportsCodexAuth(t *testing.T) {
	for _, tc := range []struct {
		name, login, want string
	}{
		{"authenticated", "exit 0", `"auth":"authenticated"`},
		{"not authenticated", "exit 1", `"auth":"not authenticated"`},
		{"unknown", "exit 2", `"auth":"unknown (`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "codex")
			script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo 'codex-cli 9.9.9'; exit 0; }\n" +
				"[ \"$1 $2\" = \"login status\" ] || exit 9\n" + tc.login + "\n"
			if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if got := codexAuth(context.Background(), executable); !strings.HasPrefix(`"auth":"`+got+`"`, tc.want) {
				t.Fatalf("auth = %q, want %s", got, tc.want)
			}
		})
	}
	if got := codexAuth(context.Background(), filepath.Join(t.TempDir(), "nope")); !strings.HasPrefix(got, "unknown (") {
		t.Fatalf("missing executable: %q", got)
	}
}

func TestClaudeAuthRow(t *testing.T) {
	write := func(body string) string {
		path := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := []struct{ name, exe, auth string }{
		{"logged in", write(`echo '{"loggedIn":true,"authMethod":"claude.ai","email":"x@y.z"}'`), "logged in (claude.ai)"},
		{"logged out", write(`echo '{"loggedIn":false}'; exit 1`), "not logged in"},
		{"unreadable", write(`echo nope`), "unknown"},
		{"missing", "/nonexistent/claude", "unknown ("},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := claudeAuth(context.Background(), tc.exe)
			if !strings.HasPrefix(got, tc.auth) {
				t.Fatalf("auth = %q, want %q", got, tc.auth)
			}
			if strings.Contains(got, "x@y.z") {
				t.Fatal("auth leaks the account")
			}
		})
	}
}

// Doctor with a claude profile prints the version and auth rows without
// failing on a logged-out CLI.
func TestDoctorClaudeProfile(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "claude")
	body := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '2.1.0 (Claude Code)'; else echo '{\"loggedIn\":false}'; exit 1; fi\n"
	if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	manifest, err := (config.Config{
		APIVersion:  config.APIVersion,
		Executables: map[string]string{claude.Name: exe},
		Projects:    map[string]config.Project{"repo": {Root: root}},
		Profiles:    map[string]config.Profile{"reviewer": {Adapter: claude.Name}},
		Workflows: map[string]config.Workflow{"review": {
			Projects: []string{"repo"},
			Steps:    []config.Step{{ID: "review", Type: config.StepAgent, Profile: "reviewer"}},
		}},
	}).Canonical(manifestAdapters())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{`"version":"2.1.0 (Claude Code)"`, `"auth":"not logged in"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %s:\n%s", want, out)
		}
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	func() {
		defer func() { os.Stdout = old; w.Close() }()
		fn()
	}()
	return <-done
}
