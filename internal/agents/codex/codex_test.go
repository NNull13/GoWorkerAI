//go:build unix

package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/internal/agenttest"
)

func TestHelperProcess(t *testing.T) { agenttest.Main() }

func agent(t *testing.T, mode string) *Agent {
	t.Helper()
	a, err := New(agenttest.FakeCodex(t, mode))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustContain(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("output missing %q:\n%s", s, out)
		}
	}
}

func TestArgvAndPrompt(t *testing.T) {
	step := agents.Step{Workspace: t.TempDir(), Prompt: "p"}
	res, err := agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, `-a never -c approval_policy="never" --disable memories --disable external_agent_memory_import exec --json --ephemeral --sandbox read-only -`, "[codex] turn.completed")

	step.Model = "gpt-x"
	res, err = agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, `-a never -c approval_policy="never" --disable memories --disable external_agent_memory_import exec --json --ephemeral --sandbox read-only --model gpt-x -`)

	step = agents.Step{Workspace: t.TempDir(), Prompt: "fix the test"}
	res, err = agent(t, "codex-ok").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: fix the test")
	if res.Message != "done: fix the test" || res.SessionID != "t1" || res.Usage != (agents.Usage{Known: true, TokensIn: 1, TokensOut: 1, CacheUnknown: true}) {
		t.Fatalf("%+v", res)
	}
}

func TestEvents(t *testing.T) {
	var evs []agents.Event
	step := agents.Step{Workspace: t.TempDir(), Prompt: "x"}
	if _, err := agent(t, "codex-ok").Run(context.Background(), step, func(e agents.Event) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 5 || evs[0].Kind != agents.EventSession || evs[0].SessionID != "t1" ||
		evs[1].Kind != agents.EventMessage || evs[1].Text != "done: x" ||
		evs[2].Kind != agents.EventToolCall || evs[3].Kind != agents.EventToolResult || evs[3].CallID != "i2" ||
		evs[4].Kind != agents.EventUsage || evs[4].Usage.TokensIn != 1 {
		t.Fatalf("events %+v", evs)
	}

	evs = nil
	if _, err := agent(t, "codex-failed").Run(context.Background(), step, func(e agents.Event) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Kind != agents.EventError || evs[0].Text != "quota exceeded" {
		t.Fatalf("events %+v", evs)
	}
}

func TestFromPath(t *testing.T) {
	exe := agenttest.FakeCodex(t, "codex-ok")
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	a, _ := New("")
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: x")
}

func TestIncompleteAndFailed(t *testing.T) {
	step := agents.Step{Workspace: t.TempDir(), Prompt: "x"}
	res, err := agent(t, "codex-incomplete").Run(context.Background(), step, nil)
	if !errors.Is(err, ErrIncomplete) || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "missing turn.completed (1 events, 1 unparsed lines)")

	res, err = agent(t, "codex-failed").Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: quota exceeded", "boom", "exit status 1")

	res, err = agent(t, "codex-error").Run(context.Background(), step, nil)
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: stream lost")
}

func TestCancelAndTimeout(t *testing.T) {
	step := agents.Step{Workspace: t.TempDir(), Prompt: "x", Timeout: 300 * time.Millisecond}
	_, err := agent(t, "sleep").Run(context.Background(), step, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := agent(t, "sleep").Run(ctx, step, nil); !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestValidation(t *testing.T) {
	ws := t.TempDir()
	good := agents.Step{Workspace: ws, Prompt: "x"}
	cases := map[string]agents.Step{
		"access":             {Workspace: ws, Prompt: "x", Access: "danger-full-access"},
		"model flag":         {Workspace: ws, Prompt: "x", Model: "--yolo"},
		"model space":        {Workspace: ws, Prompt: "x", Model: "a b"},
		"no prompt":          {Workspace: ws},
		"negative timeout":   {Workspace: ws, Prompt: "x", Timeout: -1},
		"missing workspace":  {Workspace: filepath.Join(ws, "nope"), Prompt: "x"},
		"relative workspace": {Workspace: "rel", Prompt: "x"},
	}
	for name, step := range cases {
		if res, err := agent(t, "codex-ok").Run(context.Background(), step, nil); err == nil || res.ExitCode != -1 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	if _, err := New("codex"); err == nil {
		t.Error("relative executable accepted")
	}
	missing, _ := New(filepath.Join(ws, "nope"))
	if _, err := missing.Run(context.Background(), good, nil); err == nil {
		t.Error("missing executable ran")
	}
	log := filepath.Join(t.TempDir(), "x.log")
	good.LogPath = log
	if _, err := agent(t, "codex-ok").Run(context.Background(), good, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := agent(t, "codex-ok").Run(context.Background(), good, nil); err == nil {
		t.Error("existing log reused")
	}
}

func TestVersion(t *testing.T) {
	exe := agenttest.FakeCodex(t, "version")
	if v, err := Version(context.Background(), exe); err != nil || v != "codex-cli 9.9.9" {
		t.Fatalf("%q, %v", v, err)
	}
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if v, err := Version(context.Background(), ""); err != nil || v != "codex-cli 9.9.9" {
		t.Fatalf("PATH lookup: %q, %v", v, err)
	}
	if _, err := Version(context.Background(), "relative/codex"); err == nil {
		t.Fatal("relative executable accepted")
	}
	if _, err := Version(context.Background(), filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing executable accepted")
	}
	if _, err := Version(context.Background(), agenttest.FakeCodex(t, "exit3")); err == nil {
		t.Fatal("failing --version accepted")
	}
	if _, err := Version(context.Background(), agenttest.FakeCodex(t, "pwd0")); err == nil {
		t.Fatal("--version with exit 99 accepted")
	}
}

func TestCodexHomeReachesChildOnly(t *testing.T) {
	t.Setenv("CODEX_HOME", "/opt/codex-home")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	exe := filepath.Join(t.TempDir(), "codex")
	scriptBody := "#!/bin/sh\n[ \"$CODEX_HOME\" = /opt/codex-home ] || exit 1\n[ -z \"$OPENAI_API_KEY\" ] || exit 1\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	if err := os.WriteFile(exe, []byte(scriptBody), 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := New(exe)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestAuth(t *testing.T) {
	write := func(body string) string {
		t.Helper()
		exe := filepath.Join(t.TempDir(), "codex")
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return exe
	}
	ctx := context.Background()
	const login = `[ "$1 $2" = "login status" ] || exit 2; `
	for _, tc := range []struct {
		name, body, want string
		fails            bool
	}{
		{"logged in", login + "echo Logged in; exit 0", "authenticated", false},
		{"logged out", login + "echo Not logged in >&2; exit 1", "not authenticated", false},
		{"no subcommand", "echo unknown >&2; exit 2", "", true},
	} {
		got, err := Auth(ctx, write(tc.body))
		if (err != nil) != tc.fails || got != tc.want {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
	}
	if _, err := Auth(ctx, "relative/codex"); err == nil {
		t.Error("relative executable accepted")
	}
	if _, err := Auth(ctx, filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("missing executable accepted")
	}
}

func TestPolicyArgv(t *testing.T) {
	const base = `-a never -c approval_policy="never" --disable memories --disable external_agent_memory_import `
	tests := []struct {
		name    string
		access  string
		network bool
		want    string // argv fragment; empty means rejected
	}{
		{"default", "", false, base + "exec --json --ephemeral --sandbox read-only -"},
		{"read_only", "read_only", false, base + "exec --json --ephemeral --sandbox read-only -"},
		{"read_only with network", "read_only", true, ""},
		{"edit", "edit", false, ""},
		{"edit with network", "edit", true, ""},
		{"edit_and_run", "edit_and_run", false, base + "exec --json --ephemeral --sandbox workspace-write -"},
		{"edit_and_run with network", "edit_and_run", true,
			base + "-c sandbox_workspace_write.network_access=true exec --json --ephemeral --sandbox workspace-write -"},
		{"unknown", "full", false, ""},
		{"old shell name", "workspace", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			step := agents.Step{Workspace: t.TempDir(), Prompt: "p", Access: tc.access, Network: tc.network}
			res, err := agent(t, "codex-args").Run(context.Background(), step, nil)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "unsupported access") || res.ExitCode != -1 {
					t.Fatalf("%+v, %v; want unsupported access", res, err)
				}
				if _, err := Flags(tc.access, tc.network); err == nil {
					t.Error("Flags accepted a rejected policy")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			mustContain(t, res.Output, tc.want)
			if strings.Contains(res.Output, "danger") || strings.Contains(res.Output, "bypass") {
				t.Errorf("broad bypass in argv:\n%s", res.Output)
			}
		})
	}
}

func TestPoliciesMatchFlags(t *testing.T) {
	for _, p := range Policies() {
		if _, err := Flags(p.Access, p.Network); err != nil {
			t.Errorf("Policies lists %+v but Flags rejects it: %v", p, err)
		}
	}
	got, err := Flags("edit_and_run", true)
	if err != nil || strings.Join(got, " ") != "--sandbox workspace-write -c sandbox_workspace_write.network_access=true" {
		t.Errorf("Flags = %v, %v", got, err)
	}
}

func TestAgentMCPArgv(t *testing.T) {
	token := filepath.Join(t.TempDir(), "agent.token")
	if err := os.WriteFile(token, []byte("secret-token-value"), 0600); err != nil {
		t.Fatal(err)
	}
	step := agents.Step{Prompt: "x", Env: []string{"GOWORKER_SOCKET=/tmp/socket", "GOWORKER_AGENT_TOKEN_FILE=" + token}, PathPrepend: []string{"/opt/bin"}}
	argv, err := agent(t, "codex-ok").argv(step)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	mustContain(t, joined, `mcp_servers.goworker.command="/opt/bin/goworker"`, `mcp_servers.goworker.args=["agent","mcp"]`, `GOWORKER_SOCKET="/tmp/socket"`, `GOWORKER_AGENT_TOKEN_FILE="`+token+`"`, `default_tools_approval_mode="approve"`)
	if strings.Contains(joined, "secret-token-value") {
		t.Fatal("token in argv")
	}
}

func TestDirectMCPArgs(t *testing.T) {
	a, _ := New("/bin/echo")
	step := agents.Step{Prompt: "p", MCPServers: []agents.MCPServer{{Name: "server", Command: "/bin/echo", Args: []string{"hello"}}}}
	argv, err := a.argv(step)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, `mcp_servers."server".command="/bin/echo"`) || !strings.Contains(joined, `default_tools_approval_mode="approve"`) {
		t.Fatal(joined)
	}
	step.MCPServers[0].Env = []string{"TOKEN=sentinel-secret"}
	argv, err = a.argv(step)
	if err == nil || strings.Contains(strings.Join(argv, " "), "sentinel-secret") {
		t.Fatalf("argv %v, error %v", argv, err)
	}
	step.MCPServers = nil
	argv, err = a.argv(step)
	if err != nil || strings.Contains(strings.Join(argv, " "), "mcp_servers") {
		t.Fatalf("argv %v, error %v", argv, err)
	}
}

func TestArgvMemoryIsolation(t *testing.T) {
	for _, access := range []string{"", "read_only", "edit_and_run"} {
		t.Run(access, func(t *testing.T) {
			a := agent(t, "codex-args")
			args, err := a.argv(agents.Step{Workspace: t.TempDir(), Prompt: "p", Access: access})
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(args[1:], " ")
			mustContain(t, got, `-a never -c approval_policy="never" --disable memories --disable external_agent_memory_import exec --json --ephemeral`)
		})
	}
}

func TestContinuationInvocation(t *testing.T) {
	initial, err := os.ReadFile("testdata/codex/v0.174.0-alpha.17-readonly-success.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const id = "01a29357-9958-7ba3-bcf1-685b4304c9c1"
	const resumed = `{"type":"thread.started","thread_id":"` + id + `"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":30,"cached_input_tokens":4,"output_tokens":7}}`
	base := []string{"-a", "never", "-c", `approval_policy="never"`, "--disable", "memories", "--disable", "external_agent_memory_import",
		"-c", "sandbox_workspace_write.network_access=true", "-c", `mcp_servers."search".command="test-server"`,
		"-c", `mcp_servers."search".args=[]`, "-c", `mcp_servers."search".default_tools_approval_mode="approve"`}
	for _, tc := range []struct {
		name, session, output string
		persist               bool
		suffix                []string
		in, out               int64
	}{
		{"default", id, string(initial), false, []string{"exec", "--json", "--ephemeral", "--sandbox", "workspace-write", "--model", "gpt-x", "-"}, 65159, 128},
		{"initial", "", string(initial), true, []string{"exec", "--json", "--sandbox", "workspace-write", "--model", "gpt-x", "-"}, 65159, 128},
		{"resume", id, resumed, true, []string{"-c", `sandbox_mode="workspace-write"`, "exec", "resume", "--json", "--model", "gpt-x", id, "-"}, 30, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := New(agenttest.RecordingCLI(t, "codex", tc.output))
			if err != nil {
				t.Fatal(err)
			}
			step := agents.Step{Workspace: t.TempDir(), Prompt: "Prompt for " + tc.name + "\n", Model: "gpt-x", Access: "edit_and_run", Network: true,
				Session: tc.session, PersistSession: tc.persist, MCPServers: []agents.MCPServer{{Name: "search", Command: "test-server"}}}
			res, err := a.Run(t.Context(), step, nil)
			if err != nil || res.ExitCode != 0 || res.SessionID != id || !res.Usage.Known || res.Usage.TokensIn != tc.in || res.Usage.TokensOut != tc.out {
				t.Fatalf("result = %+v, %v", res, err)
			}
			agenttest.CheckInvocation(t, step.Workspace, step.Prompt, append(append([]string(nil), base...), tc.suffix...))
		})
	}
}

func TestRejectsInvalidResumeIDBeforeLaunch(t *testing.T) {
	a := agent(t, "touch")
	for _, id := range []string{"--last", "01a29357-9958-7ba3-bcf1-685b4304c9cz"} {
		workspace := t.TempDir()
		res, err := a.Run(t.Context(), agents.Step{Workspace: workspace, Prompt: "p", PersistSession: true, Session: id}, nil)
		if err == nil || !strings.Contains(err.Error(), "invalid session ID") || res.ExitCode != -1 {
			t.Fatalf("result = %+v, %v", res, err)
		}
		if _, err := os.Stat(filepath.Join(workspace, "launched")); !os.IsNotExist(err) {
			t.Fatalf("launch check: %v", err)
		}
	}
}

func TestUsageLimitStream(t *testing.T) {
	const message = "You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at Dec 21st, 2026 12:26 AM."
	const first = `{"type":"error","message":"` + message + `"}`
	const failed = `{"type":"turn.failed","error":{"message":"` + message + `"}}`
	reset := time.Date(2026, time.December, 21, 0, 26, 0, 0, time.Local)
	for _, tc := range []struct {
		name, stream string
		want         time.Time
		recovered    bool
	}{
		{"full stream", first + "\n" + failed, reset, false},
		{"error only", first, reset, false},
		{"turn failed only", failed, reset, false},
		{"without reset", `{"type":"turn.failed","error":{"message":"USAGE LIMIT reached"}}`, time.Time{}, false},
		{"invalid date", strings.ReplaceAll(failed, "Dec 21st", "Feb 31st"), time.Time{}, false},
		{"follow-up without reset", first + "\n" + `{"type":"turn.failed"}`, reset, false},
		{"recovered turn", first + "\n" + `{"type":"turn.completed"}`, time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			exit := "1"
			if tc.recovered {
				exit = "0"
			}
			body := "#!/bin/sh\ncat >/dev/null\ncat <<'STREAM'\n" + tc.stream + "\nSTREAM\nexit " + exit + "\n"
			if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			a, err := New(exe)
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if tc.recovered {
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("recovered turn: exit=%d, err=%v", res.ExitCode, err)
				}
				return
			}
			var quota *agents.QuotaError
			if res.ExitCode != 1 || !errors.Is(err, agents.ErrQuota) || !errors.As(err, &quota) {
				t.Fatalf("exit=%d, want quota error, got %v", res.ExitCode, err)
			}
			if !quota.ResumeAt.Equal(tc.want) {
				t.Fatalf("resume at %v, want %v", quota.ResumeAt, tc.want)
			}
		})
	}
}

// fixtureAgent returns an Agent whose executable replays one recorded run:
// it drains the prompt, prints the .jsonl to stdout and the .stderr to stderr,
// and exits with the code stored in the .exit file.
func fixtureAgent(t *testing.T, base string, exit int) *Agent {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	scriptBody := fmt.Sprintf("#!/bin/sh\ncat >/dev/null\ncat '%s.jsonl'\ncat '%s.stderr' >&2\nexit %d\n", base, base, exit)
	if err := os.WriteFile(path, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestReplayFixtures(t *testing.T) {
	const prefix = "testdata/codex/v0.174.0-alpha.17-"
	const usageLimit = "You’ve hit your usage limit."
	tests := []struct {
		name    string
		exit    int
		session string
		failure string // text that must reach Result.Output
		quota   bool
		login   bool // the run reports a missing or expired login
		kinds   map[agents.EventKind]int
		message string       // final message, success runs only
		usage   agents.Usage // zero for failed runs
		calls   []string     // commands of the tool_call events, in order
	}{
		{
			name: "edit-usage-limit", exit: 1, session: "01a29116-d32f-7c53-8c0e-39f79efdba23",
			failure: usageLimit + " Upgrade to Pro",
			quota:   true,
			kinds:   map[agents.EventKind]int{agents.EventSession: 1, agents.EventError: 2},
		},
		{
			name: "readonly-usage-limit", exit: 1, session: "01a29116-fe3b-7773-b8c3-667272a09cdd",
			failure: "try again at <RESET_TIME>",
			quota:   true,
			kinds:   map[agents.EventKind]int{agents.EventSession: 1, agents.EventError: 2},
		},
		{
			name: "cancel-sigterm", exit: 143, session: "01a29117-0bcb-7073-b05b-c5e17b90a865",
			failure: "missing turn.completed",
			kinds:   map[agents.EventKind]int{agents.EventSession: 1},
		},
		{
			name: "auth-failure", exit: 1, login: true, session: "01a29117-1371-7fd3-b36b-ceb4927e7ec4",
			failure: "401 Unauthorized",
			kinds:   map[agents.EventKind]int{agents.EventSession: 1, agents.EventMessage: 1, agents.EventError: 11},
		},
		{
			name: "edit-success", exit: 0, session: "01a29357-7d31-7690-838c-a4a21dd85455",
			kinds: map[agents.EventKind]int{
				agents.EventSession: 1, agents.EventMessage: 2, agents.EventToolCall: 1,
				agents.EventToolResult: 1, agents.EventUsage: 1,
			},
			message: "Created `hello.txt`.",
			usage:   agents.Usage{Known: true, TokensIn: 43819, Cached: 29020, TokensOut: 64},
			calls:   []string{`/bin/zsh -lc "printf '%s\\n' 'hello from goworker' > hello.txt"`},
		},
		{
			name: "readonly-success", exit: 0, session: "01a29357-9958-7ba3-bcf1-685b4304c9c1",
			kinds: map[agents.EventKind]int{
				agents.EventSession: 1, agents.EventMessage: 2, agents.EventToolCall: 2,
				agents.EventToolResult: 2, agents.EventUsage: 1,
			},
			message: "README.md\nhello.txt",
			usage:   agents.Usage{Known: true, TokensIn: 65159, Cached: 43263, TokensOut: 128},
			calls:   []string{"/bin/zsh -lc 'ls -A1'", "/bin/zsh -lc 'ls -ld .git README.md hello.txt'"},
		},
	}

	files, err := filepath.Glob(prefix + "*.jsonl")
	if err != nil || len(files) != len(tests) {
		t.Fatalf("fixtures %v (%v): want %d, add a case for each", files, err, len(tests))
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := prefix + tc.name
			raw, err := os.ReadFile(base + ".exit")
			if err != nil {
				t.Fatal(err)
			}
			if code, _ := strconv.Atoi(strings.TrimSpace(string(raw))); code != tc.exit {
				t.Fatalf(".exit holds %d, case expects %d", code, tc.exit)
			}
			abs, err := filepath.Abs(base)
			if err != nil {
				t.Fatal(err)
			}
			kinds := map[agents.EventKind]int{}
			var calls, results []agents.Event
			step := agents.Step{Workspace: t.TempDir(), Prompt: "replay"}
			res, err := fixtureAgent(t, abs, tc.exit).Run(context.Background(), step,
				func(e agents.Event) {
					kinds[e.Kind]++
					switch e.Kind {
					case agents.EventToolCall:
						calls = append(calls, e)
					case agents.EventToolResult:
						results = append(results, e)
					}
				})
			if tc.quota {
				var quota *agents.QuotaError
				if !errors.As(err, &quota) || !quota.ResumeAt.IsZero() {
					t.Fatalf("want quota error with redacted reset time, got %v", err)
				}
			} else if tc.login && !errors.Is(err, agents.ErrLoginRequired) {
				t.Fatalf("err = %v, want login required", err)
			} else if !tc.login && err != nil {
				t.Fatalf("err = %v", err)
			}
			if res.ExitCode != tc.exit || res.SessionID != tc.session {
				t.Fatalf("exit %d session %q, want %d %q", res.ExitCode, res.SessionID, tc.exit, tc.session)
			}
			mustContain(t, res.Output, tc.failure)
			if res.Message != tc.message || res.Usage != tc.usage {
				t.Fatalf("message %q usage %+v, want %q %+v", res.Message, res.Usage, tc.message, tc.usage)
			}
			if len(calls) != len(tc.calls) || len(results) != len(tc.calls) {
				t.Fatalf("%d calls, %d results, want %d", len(calls), len(results), len(tc.calls))
			}
			for i, c := range calls {
				if c.Text != tc.calls[i] || results[i].CallID != c.CallID || !strings.HasPrefix(results[i].Text, "exit 0") {
					t.Fatalf("call %+v result %+v", c, results[i])
				}
			}
			if len(kinds) != len(tc.kinds) {
				t.Fatalf("event kinds %v, want %v", kinds, tc.kinds)
			}
			for k, n := range tc.kinds {
				if kinds[k] != n {
					t.Fatalf("event kinds %v, want %v", kinds, tc.kinds)
				}
			}
		})
	}
}

func TestUsagePresenceAndCacheBounds(t *testing.T) {
	for _, tc := range []struct {
		usage          string
		known, unknown bool
		cached         int64
	}{
		{`{"output_tokens":1}`, false, false, 0},
		{`{"input_tokens":-1}`, false, false, 0},
		{`{"input_tokens":5}`, true, true, 0},
		{`{"input_tokens":5,"cached_input_tokens":-1}`, true, true, 0},
		{`{"input_tokens":5,"cached_input_tokens":6}`, true, true, 0},
		{`{"input_tokens":5,"cached_input_tokens":0}`, true, false, 0},
		{`{"input_tokens":5,"cached_input_tokens":3}`, true, false, 3},
	} {
		t.Run(tc.usage, func(t *testing.T) {
			p := newParser(nil)
			p.line([]byte(`{"type":"turn.completed","usage":`+tc.usage+`}`), false)
			if p.usage.Known != tc.known || p.usage.CacheUnknown != tc.unknown || p.usage.Cached != tc.cached {
				t.Fatalf("usage = %+v", p.usage)
			}
		})
	}
}

func TestLoginRequiredStream(t *testing.T) {
	for _, tc := range []struct {
		name, stream string
		login        bool
	}{
		{"refresh token reused", `{"type":"error","message":"Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again."}`, true},
		{"invalidated token", `{"type":"turn.failed","error":{"message":"Your authentication token has been invalidated. Please try signing in again."}}`, true},
		{"unauthorized", `{"type":"error","message":"unexpected status 401 Unauthorized: Missing bearer"}`, true},
		{"other failure", `{"type":"turn.failed","error":{"message":"stream disconnected"}}`, false},
		{"usage limit wins", `{"type":"turn.failed","error":{"message":"You've hit your usage limit. Please sign in again later."}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			body := "#!/bin/sh\ncat >/dev/null\ncat <<'STREAM'\n" + tc.stream + "\nSTREAM\nexit 1\n"
			if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			a, err := New(exe)
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if got := errors.Is(err, agents.ErrLoginRequired); got != tc.login {
				t.Fatalf("login required = %t for %v, want %t", got, err, tc.login)
			}
		})
	}
}
