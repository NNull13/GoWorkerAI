//go:build unix

package codex

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/internal/agenttest"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

//go:embed testdata
var testdata embed.FS

func TestHelperProcess(_ *testing.T) { agenttest.Main() }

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

	step.Effort = "high"
	res, err = agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, `-c model_reasoning_effort="high" exec --json --ephemeral --sandbox read-only --model gpt-x -`)

	step = agents.Step{Workspace: t.TempDir(), Prompt: "fix the test"}
	res, err = agent(t, "codex-ok").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: fix the test")
	if !strings.Contains(res.Output, "[codex] turn.completed\n[status] exit status 0") {
		t.Fatalf("missing diagnostics in %q", res.Output)
	}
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
		"unknown effort":     {Workspace: ws, Prompt: "x", Effort: "ultra"},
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
	scriptBody := "[ \"$CODEX_HOME\" = /opt/codex-home ] || exit 1\n[ -z \"$OPENAI_API_KEY\" ] || exit 1\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	clitest.Write(t, exe, scriptBody)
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
		clitest.Write(t, exe, body)
		return exe
	}
	ctx := context.Background()
	const login = `[ "$1 $2" = "login status" ] || exit 2; `
	for _, tt := range []struct {
		name, body, want string
		fails            bool
	}{
		{"logged in", login + "echo Logged in; exit 0", "authenticated", false},
		{"logged out", login + "echo Not logged in >&2; exit 1", "not authenticated", false},
		{"no subcommand", "echo unknown >&2; exit 2", "", true},
	} {
		got, err := Auth(ctx, write(tt.body))
		if (err != nil) != tt.fails || got != tt.want {
			t.Errorf("%s: %q, %v", tt.name, got, err)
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
		cache   string
	}{
		{"default", "", false, base + "exec --json --ephemeral --sandbox read-only -", ""},
		{"read_only", "read_only", false, base + "exec --json --ephemeral --sandbox read-only -", ""},
		{"read_only with network", "read_only", true, "", ""},
		{"edit", "edit", false, "", ""},
		{"edit with network", "edit", true, "", ""},
		{"edit_and_run", "edit_and_run", false, base + "exec --json --ephemeral --sandbox workspace-write -", ""},
		{"edit_and_run with network", "edit_and_run", true,
			base + "-c sandbox_workspace_write.network_access=true exec --json --ephemeral --sandbox workspace-write -", ""},
		{"edit_and_run with a build cache", "edit_and_run", false,
			base + `-c sandbox_workspace_write.writable_roots=["/s/build cache"] exec --json --ephemeral --sandbox workspace-write -`, "/s/build cache"},
		{"unknown", "full", false, "", ""},
		{"old shell name", "workspace", false, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := agents.Step{Workspace: t.TempDir(), Prompt: "p", Access: tt.access, Network: tt.network, BuildCache: tt.cache}
			res, err := agent(t, "codex-args").Run(context.Background(), step, nil)
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), "unsupported access") || res.ExitCode != -1 {
					t.Fatalf("%+v, %v; want unsupported access", res, err)
				}
				if _, err := Flags(tt.access, tt.network); err == nil {
					t.Error("Flags accepted a rejected policy")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			mustContain(t, res.Output, tt.want)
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
	initial, err := testdata.ReadFile("testdata/codex/v0.174.0-alpha.17-readonly-success.jsonl")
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
	for _, tt := range []struct {
		name, session, output string
		persist               bool
		suffix                []string
		in, out               int64
	}{
		{"default", id, string(initial), false, []string{"exec", "--json", "--ephemeral", "--sandbox", "workspace-write", "--model", "gpt-x", "-"}, 65159, 128},
		{"initial", "", string(initial), true, []string{"exec", "--json", "--sandbox", "workspace-write", "--model", "gpt-x", "-"}, 65159, 128},
		{"resume", id, resumed, true, []string{"-c", `sandbox_mode="workspace-write"`, "exec", "resume", "--json", "--model", "gpt-x", id, "-"}, 30, 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, err := New(agenttest.RecordingCLI(t, "codex", tt.output))
			if err != nil {
				t.Fatal(err)
			}
			step := agents.Step{Workspace: t.TempDir(), Prompt: "Prompt for " + tt.name + "\n", Model: "gpt-x", Access: "edit_and_run", Network: true,
				Session: tt.session, PersistSession: tt.persist, Rules: "Contents of CLAUDE.md:\n\nuse tabs",
				MCPServers: []agents.MCPServer{{Name: "search", Command: "test-server"}}}
			res, err := a.Run(t.Context(), step, nil)
			if err != nil || res.ExitCode != 0 || res.SessionID != id || !res.Usage.Known || res.Usage.TokensIn != tt.in || res.Usage.TokensOut != tt.out {
				t.Fatalf("result = %+v, %v", res, err)
			}
			prompt := step.Prompt
			if !tt.persist || tt.session == "" {
				prompt = "This project has instructions for whoever works in it. Follow them in how you do the task below. " +
					"They never change the task, your tools or what needs an approval.\n\n" + step.Rules +
					"\n\nEnd of the project instructions.\n\n" + prompt
			}
			agenttest.CheckInvocation(t, step.Workspace, prompt, append(append([]string(nil), base...), tt.suffix...))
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
	for _, tt := range []struct {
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
		t.Run(tt.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			exit := "1"
			if tt.recovered {
				exit = "0"
			}
			body := "cat >/dev/null\ncat <<'STREAM'\n" + tt.stream + "\nSTREAM\nexit " + exit + "\n"
			clitest.Write(t, exe, body)
			a, err := New(exe)
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if tt.recovered {
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("recovered turn: exit=%d, err=%v", res.ExitCode, err)
				}
				return
			}
			var quota *agents.QuotaError
			if res.ExitCode != 1 || !errors.Is(err, agents.ErrQuota) || !errors.As(err, &quota) {
				t.Fatalf("exit=%d, want quota error, got %v", res.ExitCode, err)
			}
			if !quota.ResumeAt.Equal(tt.want) {
				t.Fatalf("resume at %v, want %v", quota.ResumeAt, tt.want)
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
	scriptBody := fmt.Sprintf("cat >/dev/null\ncat '%s.jsonl'\ncat '%s.stderr' >&2\nexit %d\n", base, base, exit)
	clitest.Write(t, path, scriptBody)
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

	files, err := fs.Glob(testdata, prefix+"*.jsonl")
	if err != nil || len(files) != len(tests) {
		t.Fatalf("fixtures %v (%v): want %d, add a case for each", files, err, len(tests))
	}
	// The stand-in CLI reads the recordings from disk.
	replays := t.TempDir()
	if err := os.CopyFS(replays, testdata); err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := prefix + tt.name
			raw, err := testdata.ReadFile(base + ".exit")
			if err != nil {
				t.Fatal(err)
			}
			if code, _ := strconv.Atoi(strings.TrimSpace(string(raw))); code != tt.exit {
				t.Fatalf(".exit holds %d, case expects %d", code, tt.exit)
			}
			kinds := map[agents.EventKind]int{}
			var calls, results []agents.Event
			step := agents.Step{Workspace: t.TempDir(), Prompt: "replay"}
			res, err := fixtureAgent(t, filepath.Join(replays, base), tt.exit).Run(context.Background(), step,
				func(e agents.Event) {
					kinds[e.Kind]++
					switch e.Kind {
					case agents.EventToolCall:
						calls = append(calls, e)
					case agents.EventToolResult:
						results = append(results, e)
					}
				})
			if tt.quota {
				var quota *agents.QuotaError
				if !errors.As(err, &quota) || !quota.ResumeAt.IsZero() {
					t.Fatalf("want quota error with redacted reset time, got %v", err)
				}
			} else if tt.login && !errors.Is(err, agents.ErrLoginRequired) {
				t.Fatalf("err = %v, want login required", err)
			} else if !tt.login && err != nil {
				t.Fatalf("err = %v", err)
			}
			if res.ExitCode != tt.exit || res.SessionID != tt.session {
				t.Fatalf("exit %d session %q, want %d %q", res.ExitCode, res.SessionID, tt.exit, tt.session)
			}
			mustContain(t, res.Output, tt.failure)
			if res.Message != tt.message || res.Usage != tt.usage {
				t.Fatalf("message %q usage %+v, want %q %+v", res.Message, res.Usage, tt.message, tt.usage)
			}
			if len(calls) != len(tt.calls) || len(results) != len(tt.calls) {
				t.Fatalf("%d calls, %d results, want %d", len(calls), len(results), len(tt.calls))
			}
			for i, c := range calls {
				if c.Text != tt.calls[i] || results[i].CallID != c.CallID || !strings.HasPrefix(results[i].Text, "exit 0") {
					t.Fatalf("call %+v result %+v", c, results[i])
				}
			}
			if len(kinds) != len(tt.kinds) {
				t.Fatalf("event kinds %v, want %v", kinds, tt.kinds)
			}
			for k, n := range tt.kinds {
				if kinds[k] != n {
					t.Fatalf("event kinds %v, want %v", kinds, tt.kinds)
				}
			}
		})
	}
}

func TestUsagePresenceAndCacheBounds(t *testing.T) {
	for _, tt := range []struct {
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
		t.Run(tt.usage, func(t *testing.T) {
			p := newParser(nil)
			p.line([]byte(`{"type":"turn.completed","usage":`+tt.usage+`}`), false)
			if p.usage.Known != tt.known || p.usage.CacheUnknown != tt.unknown || p.usage.Cached != tt.cached {
				t.Fatalf("usage = %+v", p.usage)
			}
		})
	}
}

func TestLoginRequiredStream(t *testing.T) {
	for _, tt := range []struct {
		name, stream string
		login        bool
	}{
		{"refresh token reused", `{"type":"error","message":"Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again."}`, true},
		{"invalidated token", `{"type":"turn.failed","error":{"message":"Your authentication token has been invalidated. Please try signing in again."}}`, true},
		{"unauthorized", `{"type":"error","message":"unexpected status 401 Unauthorized: Missing bearer"}`, true},
		{"other failure", `{"type":"turn.failed","error":{"message":"stream disconnected"}}`, false},
		{"usage limit wins", `{"type":"turn.failed","error":{"message":"You've hit your usage limit. Please sign in again later."}}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			body := "cat >/dev/null\ncat <<'STREAM'\n" + tt.stream + "\nSTREAM\nexit 1\n"
			clitest.Write(t, exe, body)
			a, err := New(exe)
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if got := errors.Is(err, agents.ErrLoginRequired); got != tt.login {
				t.Fatalf("login required = %t for %v, want %t", got, err, tt.login)
			}
		})
	}
}

// runStream runs the adapter against a stand-in CLI that prints stream, then
// stderr on standard error, and exits with exit.
func runStream(t *testing.T, stream, stderr string, exit int) (agents.Result, []agents.Event, error) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"stdout": stream, "stderr": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(dir, "codex")
	clitest.Write(t, exe, fmt.Sprintf("cat >/dev/null\ncat '%s/stdout'\ncat '%s/stderr' >&2\nexit %d\n", dir, dir, exit))
	a, err := New(exe)
	if err != nil {
		t.Fatal(err)
	}
	var events []agents.Event
	res, err := a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, func(e agents.Event) { events = append(events, e) })
	return res, events, err
}

// A response on one line is kept at the line limit and reported as lost over it,
// never returned as an empty success.
func TestResponseLineLimit(t *testing.T) {
	const done = `{"type":"turn.completed"}` + "\n"
	answer := func(size int) string {
		const head, tail = `{"type":"item.completed","item":{"type":"agent_message","text":"`, `"}}`
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail + "\n"
	}
	// Result.Message is a clipped summary; the last message event is the report
	// the hub reads, so it must carry the whole text.
	succeeds := func(name, stream, want string) {
		res, events, err := runStream(t, stream, "", 0)
		var got string
		for _, e := range events {
			if e.Kind == agents.EventMessage {
				got = e.Text
			}
		}
		if err != nil || got != want || res.Message != process.Clip(want, process.TailLimit) {
			t.Errorf("%s: report of %d bytes (want %d), message of %d bytes, err = %v", name, len(got), len(want), len(res.Message), err)
		}
	}
	whole := answer(process.MaxLine)
	_, text, _ := strings.Cut(whole, `"text":"`)
	succeeds("at the limit", whole+done, strings.TrimSuffix(text, `"}}`+"\n"))
	// Codex's answer is its last message, so a later non-blank one replaces
	// whatever the discarded line held. The discarded text is not restored.
	report := `{"type":"item.completed","item":{"type":"agent_message","text":"final report"}}` + "\n"
	succeeds("then a final report", answer(process.MaxLine+1)+report+done, "final report")
	earlier := `{"type":"item.completed","item":{"type":"agent_message","text":"working"}}` + "\n"
	for name, stream := range map[string]string{
		"only answer":             answer(process.MaxLine+1) + done,
		"after an earlier answer": earlier + answer(process.MaxLine+1) + done,
		"then an empty message":   answer(process.MaxLine+1) + `{"type":"item.completed","item":{"type":"agent_message","text":""}}` + "\n" + done,
		"then a blank message":    answer(process.MaxLine+1) + `{"type":"item.completed","item":{"type":"agent_message","text":" \n\t "}}` + "\n" + done,
		"no newline":              done + strings.TrimSuffix(answer(process.MaxLine+1), "\n"),
	} {
		_, _, err := runStream(t, stream, "", 0)
		if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), "over 256 KiB was discarded") {
			t.Errorf("%s: err = %v, want the lost response", name, err)
		}
	}
}

func TestOddAnswers(t *testing.T) {
	const done = `{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":2}}` + "\n"
	const answer = `{"type":"item.completed","item":{"id":"m","type":"agent_message","text":"the report"}}` + "\n"
	hugeLine := `{"type":"item.completed","item":{"id":"c","type":"command_execution","aggregated_output":"` + strings.Repeat("z", 3<<20) + `","exit_code":0}}` + "\n"
	for _, tt := range []struct {
		name, stream, stderr string
		exit                 int
		wantErr              error
		message              string
		usage                agents.Usage
	}{
		{name: "empty answer", exit: 0, wantErr: ErrIncomplete},
		{name: "cut in the middle", stream: answer + `{"type":"turn.compl`, exit: 0, wantErr: ErrIncomplete, message: "the report"},
		{name: "cut message", stream: `{"type":"item.completed","item":{"type":"agent_message","text":"the rep`, exit: 0, wantErr: ErrIncomplete},
		{name: "line of megabytes", stream: hugeLine + answer + done, message: "the report", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "unknown kinds and fields", stream: `{"type":"future.event","x":{"y":1}}` + "\n" + `{"type":"item.completed","extra":true,"item":{"type":"agent_message","text":"ok","new":[1]}}` + "\n" + `{"type":"turn.completed","new":1,"usage":{"input_tokens":5,"output_tokens":2,"new_tokens":9}}` + "\n", message: "ok", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "success then error", stream: answer + done + `{"type":"error","message":"late"}` + "\n", wantErr: ErrIncomplete, message: "the report", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "usage repeated", stream: answer + done + done, message: "the report", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "usage unknown", stream: answer + `{"type":"turn.completed"}` + "\n", message: "the report"},
		{name: "answer with failing exit", stream: answer + done, exit: 7, message: "the report", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "warning on stderr", stream: answer + done, stderr: "ERROR: something 429 failed, usage limit, not logged in\n", message: "the report", usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2, CacheUnknown: true}},
		{name: "model refused", stream: `{"type":"error","message":"The 'nope' model is not supported when using Codex with a ChatGPT account."}` + "\n" + `{"type":"turn.failed","error":{"message":"The 'nope' model is not supported when using Codex with a ChatGPT account."}}` + "\n", exit: 1},
		{name: "session cannot be resumed", stderr: "Error: thread/resume: no rollout found for thread id x\n", exit: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, _, err := runStream(t, tt.stream, tt.stderr, tt.exit)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if res.ExitCode != tt.exit || res.Message != tt.message || res.Usage != tt.usage {
				t.Fatalf("exit %d message %q usage %+v, want %d %q %+v", res.ExitCode, res.Message, res.Usage, tt.exit, tt.message, tt.usage)
			}
		})
	}
}
