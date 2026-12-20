package main

import (
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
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
			path := writeDoctorManifest(t, root, agents.Codex, tc.binding)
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
	path := writeDoctorManifest(t, root, agents.Fake, nil)
	if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
		t.Fatal(err)
	}
}

func writeDoctorManifest(t *testing.T, root, adapter string, binding map[string]string) string {
	t.Helper()
	return writeDoctorPolicyManifest(t, root, adapter, binding, "", false)
}

func writeDoctorPolicyManifest(t *testing.T, root, adapter string, binding map[string]string, access string, network bool) string {
	t.Helper()
	executables := ""
	if binding != nil {
		data, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		executables = fmt.Sprintf(`"executables":%s,`, data)
	}
	data := fmt.Appendf(nil, `{
		"apiVersion":"goworker/v1",
		%s
		"projects":{"repo":{"root":%q}},
		"profiles":{"agent":{"adapter":%q,"access":%q,"network":%t}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"agent","type":"agent","profile":"agent"}]}}
	}`, executables, root, adapter, access, network)
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
	path := writeDoctorManifest(t, root, claude.Name, map[string]string{claude.Name: exe})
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
	return captureCLIStream(t, &os.Stdout, fn)
}

func captureCLIStream(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := *stream
	*stream = w
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() { b, err := io.ReadAll(r); done <- result{b, err} }()
	func() {
		defer func() { *stream = old; w.Close() }()
		fn()
	}()
	output := <-done
	if output.err != nil {
		t.Fatal(output.err)
	}
	return string(output.data)
}

// Doctor prints the effective policy and the flags that enforce it.
func TestDoctorPrintsPolicyAndFlags(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "tool")
	body := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '1.0.0'; else exit 1; fi\n"
	if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		adapter, access string
		network         bool
		want            []string
	}{
		{agents.Codex, "edit_and_run", false, []string{`"access":"edit_and_run"`, `"network":"false"`, `"flags":"--sandbox workspace-write"`}},
		{agents.Codex, "edit_and_run", true, []string{`"network":"true"`, `"flags":"--sandbox workspace-write -c sandbox_workspace_write.network_access=true"`}},
		{claude.Name, "edit", false, []string{`"access":"edit"`, `--tools Read,Grep,Glob,Edit,Write`, `--disallowedTools Bash,NotebookEdit,WebFetch,WebSearch`}},
		{agents.Fake, "edit", true, []string{`"access":"edit"`, `"network":"true"`, `"flags":""`}},
	} {
		t.Run(tc.adapter+"/"+tc.access, func(t *testing.T) {
			root := t.TempDir()
			path := writeDoctorPolicyManifest(t, root, tc.adapter, map[string]string{tc.adapter: exe}, tc.access, tc.network)
			if tc.adapter == agents.Fake {
				path = writeDoctorPolicyManifest(t, root, tc.adapter, nil, tc.access, tc.network)
			}
			out := captureStdout(t, func() {
				if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
					t.Fatal(err)
				}
			})
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("doctor output missing %s:\n%s", want, out)
				}
			}
		})
	}
}

func TestDoctorProbesSharedAdapterOnce(t *testing.T) {
	root := t.TempDir()
	counter := filepath.Join(root, "invocations")
	exe := filepath.Join(root, "claude")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %q\nif [ \"$1\" = --version ]; then echo '2.1.0'; else echo '{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}'; fi\n", counter)
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifestData := fmt.Appendf(nil, `{
		"apiVersion":"goworker/v1",
		"executables":{"claude":%q},
		"projects":{"repo":{"root":%q}},
		"profiles":{
			"implementer":{"adapter":"claude","access":"edit"},
			"reviewer":{"adapter":"claude","access":"read_only"},
			"tester":{"adapter":"claude","access":"edit_and_run"}
		},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"s","type":"agent","profile":"reviewer"}]}}
	}`, exe, root)
	manifestPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := run(context.Background(), []string{"--state-dir", root, "doctor", manifestPath}); err != nil {
			t.Fatal(err)
		}
	})
	if got := len(strings.Split(strings.TrimSpace(out), "\n")); got != 3 {
		t.Fatalf("doctor rows = %d, want 3:\n%s", got, out)
	}
	calls, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	// One --version probe + one auth status probe across all 3 claude profiles.
	if got := strings.Count(string(calls), "x"); got != 2 {
		t.Fatalf("claude subprocess invocations = %d, want 2", got)
	}
}

func TestServeExtraArgsAndOfflineCommandsWithoutStateDir(t *testing.T) {
	if err := run(context.Background(), []string{"serve", "unexpected"}); cli.ExitStatus(err) != 2 || strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("serve extra args = %v (exit %d)", err, cli.ExitStatus(err))
	}

	t.Setenv("GOWORKER_STATE_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	path := writeDoctorManifest(t, root, agents.Fake, nil)
	_ = captureStdout(t, func() {
		if err := run(context.Background(), []string{"config", "validate", path}); err != nil {
			t.Fatalf("offline config validate without state dir failed: %v", err)
		}
		if err := run(context.Background(), []string{"doctor", path}); err != nil {
			t.Fatalf("offline doctor without state dir failed: %v", err)
		}
	})
}
