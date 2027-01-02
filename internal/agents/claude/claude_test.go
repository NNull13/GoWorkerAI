//go:build unix

package claude

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/internal/agenttest"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

//go:embed testdata
var testdata embed.FS

// script writes an executable named claude with the given /bin/sh body.
func script(t *testing.T, body string) *Agent {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	clitest.Write(t, path, body)
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

const successResult = `{"type":"result","subtype":"success","is_error":false,"result":"done","total_cost_usd":0.5,` +
	`"usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}`

func TestTurnLimitFailure(t *testing.T) {
	a := script(t, emit(0, `{"type":"result","subtype":"error_max_turns","is_error":true}`))
	_, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p", MaxTurns: 3}, nil)
	if err == nil || !strings.Contains(err.Error(), "turn limit reached (3)") {
		t.Fatalf("got %v", err)
	}
}

// emit returns a script body that drains stdin and prints lines.
func emit(exit int, lines ...string) string {
	var b strings.Builder
	b.WriteString("cat >/dev/null\n")
	for _, l := range lines {
		fmt.Fprintf(&b, "printf '%%s\\n' '%s'\n", l)
	}
	fmt.Fprintf(&b, "exit %d", exit)
	return b.String()
}

func mustContain(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("output missing %q:\n%s", s, out)
		}
	}
}

func TestArgv(t *testing.T) {
	// The script echoes its argv and stdin in the result text.
	a := script(t, `in=$(cat); args=$(printf '%s' "$*" | sed 's/"/\\"/g'); printf '{"type":"result","subtype":"success","result":"%s|%s"}\n' "$args" "$in"`)
	const head = "-p --output-format stream-json --verbose --permission-mode dontAsk --restricted "
	const tail = " --strict-mcp-config --setting-sources user --no-session-persistence"
	const sandbox = `--settings {"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":false,"autoAllowBashIfSandboxed":true`
	tests := []struct {
		name string
		step agents.Step
		want string // empty means the policy is rejected
	}{
		{"default", agents.Step{Prompt: "review it"},
			head + "--tools Read,Grep,Glob --allowedTools Read,Grep,Glob --disallowedTools Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch" + tail + "|review it"},
		{"read_only with model", agents.Step{Prompt: "p", Access: "read_only", Model: "sonnet"},
			tail + " --model sonnet|p"},
		{"effort", agents.Step{Prompt: "p", Model: "sonnet", Effort: "high"}, tail + " --model sonnet --effort high|p"},
		{"turn limit", agents.Step{Prompt: "p", MaxTurns: 7}, tail + " --max-turns 7|p"},
		{"read_only with network", agents.Step{Prompt: "p", Access: "read_only", Network: true},
			head + "--tools Read,Grep,Glob,WebFetch,WebSearch --allowedTools Read,Grep,Glob,WebFetch,WebSearch --disallowedTools Bash,Edit,Write,NotebookEdit" + tail},
		{"edit", agents.Step{Prompt: "p", Access: "edit"},
			head + "--tools Read,Grep,Glob,Edit,Write --allowedTools Read,Grep,Glob,Edit,Write --disallowedTools Bash,NotebookEdit,WebFetch,WebSearch" + tail},
		{"edit with network", agents.Step{Prompt: "p", Access: "edit", Network: true},
			"--allowedTools Read,Grep,Glob,Edit,Write,WebFetch,WebSearch --disallowedTools Bash,NotebookEdit" + tail},
		{"edit_and_run", agents.Step{Prompt: "p", Access: "edit_and_run"},
			"--allowedTools Read,Grep,Glob,Edit,Write,Bash --disallowedTools NotebookEdit,WebFetch,WebSearch " + sandbox + `}}` + tail},
		{"edit_and_run with network", agents.Step{Prompt: "p", Access: "edit_and_run", Network: true},
			"--allowedTools Read,Grep,Glob,Edit,Write,Bash,WebFetch,WebSearch --disallowedTools NotebookEdit " + sandbox + `,"network":{"allowedDomains":["*"]}}}` + tail},
		{"edit_and_run with private paths", agents.Step{Prompt: "p", Access: "edit_and_run", DenyRead: []string{"/s/operator.token", "/s/a b"}, AllowRead: []string{"/s/a b/t_1"}},
			sandbox + `,"filesystem":{"denyRead":["/s/operator.token","/s/a b"],"allowRead":["/s/a b/t_1"]}}}` + tail},
		{"edit_and_run with a build cache", agents.Step{Prompt: "p", Access: "edit_and_run", BuildCache: "/s/build cache"},
			sandbox + `,"filesystem":{"allowWrite":["/s/build cache"]}}}` + tail},
		{"unknown access", agents.Step{Prompt: "p", Access: "workspace"}, ""},
		{"bypass name", agents.Step{Prompt: "p", Access: "bypassPermissions"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.step.Workspace = t.TempDir()
			res, err := a.Run(context.Background(), tt.step, nil)
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), "unsupported access") || res.ExitCode != -1 {
					t.Fatalf("%+v, %v; want unsupported access", res, err)
				}
				return
			}
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("%+v, %v", res, err)
			}
			mustContain(t, res.Message, tt.want)
			if strings.Contains(res.Message, "bypassPermissions") || strings.Contains(res.Message, "dangerously") {
				t.Errorf("broad bypass in argv: %s", res.Message)
			}
		})
	}
}

func TestPoliciesMatchFlags(t *testing.T) {
	if got := len(Policies()); got != 6 {
		t.Fatalf("Policies = %d pairs, want 6", got)
	}
	for _, p := range Policies() {
		if _, err := Flags(p.Access, p.Network); err != nil {
			t.Errorf("Policies lists %+v but Flags rejects it: %v", p, err)
		}
	}
	if _, err := Flags("edit", false); err != nil {
		t.Error(err)
	}
	if _, err := Flags("root", false); err == nil {
		t.Error("Flags accepted an unknown access")
	}
}

func TestInvalidSteps(t *testing.T) {
	a := script(t, emit(0, successResult))
	tests := []struct {
		name string
		step agents.Step
		want string
	}{
		{"no prompt", agents.Step{}, "needs a prompt"},
		{"negative timeout", agents.Step{Prompt: "p", Timeout: -time.Second}, "negative timeout"},
		{"model flag", agents.Step{Prompt: "p", Model: "--dangerously-skip-permissions"}, "invalid model"},
		{"model space", agents.Step{Prompt: "p", Model: "a b"}, "invalid model"},
		{"unknown effort", agents.Step{Prompt: "p", Effort: "ultra"}, "invalid effort"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.step.Workspace = t.TempDir()
			res, err := a.Run(context.Background(), tt.step, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) || res.ExitCode != -1 {
				t.Fatalf("%+v, %v; want error containing %q", res, err, tt.want)
			}
		})
	}
	step := agents.Step{Workspace: filepath.Join(t.TempDir(), "missing"), Prompt: "p"}
	if _, err := a.Run(context.Background(), step, nil); err == nil {
		t.Fatal("missing workspace accepted")
	}
}

func TestNewRejectsRelativeExecutable(t *testing.T) {
	if _, err := New("claude"); err == nil {
		t.Fatal("relative executable accepted")
	}
	if _, err := New(""); err != nil {
		t.Fatal(err)
	}
	if _, err := Version(context.Background(), "rel/claude"); err == nil {
		t.Fatal("Version accepted a relative executable")
	}
}

func TestMissingResult(t *testing.T) {
	a := script(t, emit(0, `{"type":"system","subtype":"init","session_id":"s1"}`, `not json`))
	step := agents.Step{Workspace: t.TempDir(), Prompt: "p"}
	res, err := a.Run(context.Background(), step, nil)
	if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), "missing result") || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "missing result (1 events, 1 unparsed lines)")
	if res.SessionID != "s1" {
		t.Fatalf("session %q", res.SessionID)
	}
}

func TestFailedResultWithExitZero(t *testing.T) {
	a := script(t, emit(0, `{"type":"result","subtype":"success","is_error":true,"result":"boom","api_error":"overloaded"}`))
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), "boom (overloaded)") {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestNonZeroExitIsNotAnError(t *testing.T) {
	a := script(t, emit(1, `{"type":"result","subtype":"success","is_error":true,"result":"boom"}`)+"\n")
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil || res.ExitCode != 1 || res.Failure != "boom" {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: boom", "[status]")
}

func TestUsageAndCost(t *testing.T) {
	a := script(t, emit(0, successResult))
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := agents.Usage{Known: true, TokensIn: 8, TokensOut: 2, Cached: 3, Cost: agents.Cost{Known: true, MicroUSD: 500000}}
	if res.Usage != want || res.Message != "done" {
		t.Fatalf("%+v", res)
	}

	noCost := `{"type":"result","subtype":"success","result":"x","usage":{"input_tokens":1,"output_tokens":1}}`
	res, err = script(t, emit(0, noCost)).Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil || !res.Usage.Known || res.Usage.Cost.Known || res.Usage.Cost.MicroUSD != 0 {
		t.Fatalf("%+v, %v", res.Usage, err)
	}

	noUsage := `{"type":"result","subtype":"success","result":"x"}`
	res, err = script(t, emit(0, noUsage)).Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil || res.Usage != (agents.Usage{}) {
		t.Fatalf("%+v, %v", res.Usage, err)
	}
}

func TestCancelAndTimeout(t *testing.T) {
	a := script(t, "cat >/dev/null; exec sleep 60")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := a.Run(ctx, agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	step := agents.Step{Workspace: t.TempDir(), Prompt: "p", Timeout: 200 * time.Millisecond}
	if _, err := a.Run(context.Background(), step, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestEnvAllowlist(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "tok")
	a := script(t, `cat >/dev/null; printf '{"type":"result","subtype":"success","result":"key=[%s] tok=[%s] cache=[%s]"}\n' "$ANTHROPIC_API_KEY" "$CLAUDE_CODE_OAUTH_TOKEN" "$GOCACHE"`)
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p", BuildCache: "/s/cache"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Message, "key=[] tok=[] cache=[/s/cache]")
}

func TestVersion(t *testing.T) {
	a := script(t, `echo "2.1.353 (Claude Code)"`)
	v, err := Version(context.Background(), a.executable)
	if err != nil || v != "2.1.353 (Claude Code)" {
		t.Fatalf("%q, %v", v, err)
	}
	if _, err := Version(context.Background(), script(t, "exit 3").executable); err == nil {
		t.Fatal("failing --version accepted")
	}
	if _, err := Version(context.Background(), script(t, "true").executable); err == nil {
		t.Fatal("empty --version accepted")
	}
	if _, err := Version(context.Background(), "/nonexistent/claude"); err == nil {
		t.Fatal("missing executable accepted")
	}
}

func TestAuthStatus(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"logged in", `echo '{"loggedIn":true,"authMethod":"claude.ai","email":"a@b.c"}'`, "logged in (claude.ai)"},
		{"logged in without method", `echo '{"loggedIn":true}'`, "logged in"},
		{"logged out", `echo '{"loggedIn":false}'; exit 1`, "not logged in"},
		{"garbage", `echo nope`, "unknown"},
		{"no field", `echo '{}'`, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := AuthStatus(context.Background(), script(t, tt.body).executable)
			if err != nil || got != tt.want {
				t.Fatalf("%q, %v; want %q", got, err, tt.want)
			}
		})
	}
	if got, err := AuthStatus(context.Background(), "/nonexistent/claude"); err == nil || got != "unknown" {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestAgentAllowedTool(t *testing.T) {
	a := script(t, "exit 0")
	agentEnv := []string{"GOWORKER_SOCKET=/tmp/socket", "GOWORKER_AGENT_TOKEN_FILE=/tmp/token"}

	flagValue := func(argv []string, flag string) string {
		for i := range len(argv) - 1 {
			if argv[i] == flag {
				return argv[i+1]
			}
		}
		return ""
	}

	for _, access := range []string{"read_only", "edit"} {
		t.Run(access, func(t *testing.T) {
			argv, err := a.argv(agents.Step{Prompt: "x", Access: access, Env: agentEnv})
			if err != nil {
				t.Fatal(err)
			}
			if got := flagValue(argv, "--permission-mode"); got != "dontAsk" {
				t.Fatalf("permission-mode = %q, want dontAsk", got)
			}
			tools := strings.Split(flagValue(argv, "--tools"), ",")
			if !slices.Contains(tools, "Bash") {
				t.Fatalf("--tools missing Bash: %v", tools)
			}
			allowed := strings.Split(flagValue(argv, "--allowedTools"), ",")
			if !slices.Contains(allowed, "Bash(goworker agent:*)") {
				t.Fatalf("--allowedTools missing Bash(goworker agent:*): %v", allowed)
			}
			if slices.Contains(allowed, "Bash") {
				t.Fatalf("--allowedTools must not allow bare Bash for %s: %v", access, allowed)
			}
			disallowed := strings.Split(flagValue(argv, "--disallowedTools"), ",")
			if slices.Contains(disallowed, "Bash") {
				t.Fatalf("--disallowedTools must not block Bash for %s: %v", access, disallowed)
			}
		})
	}
}

func TestDirectMCPArgs(t *testing.T) {
	a, _ := New("/bin/echo")
	step := agents.Step{Prompt: "p", MCPServers: []agents.MCPServer{{Name: "server", Command: "/bin/echo", Env: []string{"TOKEN=sentinel-secret"}}}}
	argv, err := a.argv(step)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "mcp__server__*") || strings.Contains(joined, "sentinel-secret") {
		t.Fatal(joined)
	}
	step.MCPServers = nil
	argv, err = a.argv(step)
	if err != nil || strings.Contains(strings.Join(argv, " "), "mcp__server") {
		t.Fatalf("argv %v, error %v", argv, err)
	}
}

func TestDirectMCPConfigLifecycle(t *testing.T) {
	dir := t.TempDir()
	a := script(t, `while [ "$#" -gt 0 ]; do if [ "$1" = "--mcp-config" ]; then shift; config="$1"; fi; shift; done
mode=$(stat -f %Lp "$config" 2>/dev/null) || mode=$(stat -c %a "$config")
[ "$mode" = 600 ] || exit 11
/usr/bin/grep -q 'sentinel-secret' "$config" || exit 12
cat >/dev/null
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	step := agents.Step{Workspace: t.TempDir(), Prompt: "p", LogPath: filepath.Join(dir, "step.log"), MCPServers: []agents.MCPServer{{Name: "server", Command: "/bin/echo", Env: []string{"TOKEN=sentinel-secret"}}}}
	result, err := a.Run(context.Background(), step, nil)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("result %+v: %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcp.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config still exists: %v", err)
	}
	log, err := os.ReadFile(step.LogPath)
	if err != nil || strings.Contains(string(log), "sentinel-secret") {
		t.Fatalf("secret in log or read error: %v", err)
	}
}

func TestSkillsPluginLifecycle(t *testing.T) {
	a := script(t, `while [ "$#" -gt 0 ]; do
  case "$1" in
   --plugin-dir) shift; plugin="$1";;
   --tools) shift; tools="$1";;
   --allowedTools) shift; allowed="$1";;
  esac
  shift
 done
 [ -f "$plugin/.claude-plugin/plugin.json" ] || exit 11
 [ -f "$plugin/skills/review/SKILL.md" ] || exit 12
 case ",$tools," in *,Skill,*) ;; *) exit 13;; esac
 case ",$allowed," in *,Skill,*) ;; *) exit 14;; esac
 cat >/dev/null
 printf '{"type":"result","subtype":"success","result":"%s"}\n' "$plugin"`)
	dir := t.TempDir()
	workspace := filepath.Join(dir, "work")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	doc := []byte("---\nname: review\ndescription: Review\n---\nReview.\n")
	step := agents.Step{Workspace: workspace, LogPath: filepath.Join(dir, "run.log"), Prompt: "p", Skills: []skills.Skill{{Name: "review", Description: "Review", Files: []skills.File{{Path: "SKILL.md", Data: doc}}}}}
	res, err := a.Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v: %v", res, err)
	}
	if strings.HasPrefix(res.Message, workspace+string(filepath.Separator)) {
		t.Fatalf("plugin inside workspace: %s", res.Message)
	}
	if _, err := os.Stat(res.Message); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plugin not removed: %v", err)
	}
}

func TestAutoMemoryDisabled(t *testing.T) {
	a := script(t, `cat >/dev/null; printf '{"type":"result","subtype":"success","result":"%s"}\n' "$CLAUDE_CODE_DISABLE_AUTO_MEMORY"`)
	env := make([]string, 1, 2)
	env[0] = "EXAMPLE=value"
	backing := env[:2]
	backing[1] = "unchanged"
	res, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "p", Env: env}, nil)
	if err != nil || res.Message != "1" {
		t.Fatalf("result %+v, error %v", res, err)
	}
	if len(env) != 1 || backing[0] != "EXAMPLE=value" || backing[1] != "unchanged" {
		t.Fatalf("caller environment mutated: %v", backing)
	}
}

func TestProjectRules(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		step agents.Step
		want bool
	}{
		{"new conversation", agents.Step{Rules: "use tabs"}, true},
		{"kept conversation starts", agents.Step{Rules: "use tabs", PersistSession: true}, true},
		{"conversation goes on", agents.Step{Rules: "use tabs", PersistSession: true, Session: "s"}, false},
		{"no rules", agents.Step{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.step.Prompt = "do it"
			got := tt.step.PromptWithRules(tt.step.PersistSession && tt.step.Session != "")
			if !tt.want && got != "do it" || tt.want && (!strings.Contains(got, "\n\nuse tabs\n\n") || !strings.HasSuffix(got, "\n\ndo it")) {
				t.Errorf("prompt = %q", got)
			}
		})
	}
	// The rules reach the CLI on stdin, and the repository's settings stay out.
	workspace := t.TempDir()
	a, err := New(agenttest.RecordingCLI(t, "claude", successResult))
	if err != nil {
		t.Fatal(err)
	}
	step := agents.Step{Workspace: workspace, LogPath: filepath.Join(t.TempDir(), "run.log"), Prompt: "do it", Rules: "use tabs"}
	if _, err := a.Run(t.Context(), step, nil); err != nil {
		t.Fatal(err)
	}
	agenttest.CheckInvocation(t, workspace, step.PromptWithRules(false), []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "dontAsk", "--restricted",
		"--tools", "Read,Grep,Glob", "--allowedTools", "Read,Grep,Glob", "--disallowedTools", "Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch",
		"--strict-mcp-config", "--setting-sources", "user", "--no-session-persistence"})
}

func TestContinuationInvocation(t *testing.T) {
	initial, err := testdata.ReadFile("testdata/claude/v2.1.353-readonly-success.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const id = "00000000-0000-4000-8000-000000000001"
	const resumed = `{"type":"system","subtype":"init","session_id":"` + id + `"}
` + successResult
	base := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "dontAsk", "--restricted",
		"--tools", "Read,Grep,Glob,Edit,Write,Bash,mcp__search__*", "--allowedTools", "Read,Grep,Glob,Edit,Write,Bash,mcp__search__*",
		"--disallowedTools", "NotebookEdit,WebFetch,WebSearch", "--settings",
		`{"sandbox":{"enabled":true,"failIfUnavailable":true,"allowUnsandboxedCommands":false,"autoAllowBashIfSandboxed":true}}`,
		"--strict-mcp-config", "--setting-sources", "user"}
	for _, tt := range []struct {
		name, session, output string
		persist               bool
		in, out, microUSD     int64
	}{
		{"default", id, string(initial), false, 44112, 60, 113528},
		{"initial", "", string(initial), true, 44112, 60, 113528},
		{"resume", id, resumed, true, 8, 2, 500000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, err := New(agenttest.RecordingCLI(t, "claude", tt.output))
			if err != nil {
				t.Fatal(err)
			}
			workspace, logs := t.TempDir(), t.TempDir()
			step := agents.Step{Workspace: workspace, LogPath: filepath.Join(logs, "run.log"), Prompt: "Prompt for " + tt.name + "\n",
				Model: "sonnet", Access: "edit_and_run", MaxTurns: 7, Session: tt.session, PersistSession: tt.persist,
				MCPServers: []agents.MCPServer{{Name: "search", Command: "test-server"}}}
			res, err := a.Run(t.Context(), step, nil)
			if err != nil || res.ExitCode != 0 || res.SessionID != id || !res.Usage.Known || res.Usage.TokensIn != tt.in ||
				res.Usage.TokensOut != tt.out || res.Usage.Cost != (agents.Cost{Known: true, MicroUSD: tt.microUSD}) {
				t.Fatalf("result = %+v, %v", res, err)
			}
			argv := slices.Clone(base)
			if !tt.persist {
				argv = append(argv, "--no-session-persistence")
			}
			argv = append(argv, "--model", "sonnet", "--max-turns", "7", "--mcp-config", filepath.Join(logs, "mcp.json"))
			if tt.persist && tt.session != "" {
				argv = append(argv, "--resume", tt.session)
			}
			agenttest.CheckInvocation(t, workspace, step.Prompt, argv)
			if memory, err := os.ReadFile(filepath.Join(workspace, "recorded-auto-memory")); err != nil || string(memory) != "1" {
				t.Fatalf("auto memory disable setting = %q, %v", memory, err)
			}
		})
	}
}

func TestRejectsInvalidResumeIDBeforeLaunch(t *testing.T) {
	a := script(t, "touch launched")
	for _, id := range []string{"--resume", "00000000-0000-4000-8000-00000000000z"} {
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

func TestUsageLimitResult(t *testing.T) {
	for _, tt := range []struct {
		name, result string
		exit         int
		want         time.Time
		ok           bool
	}{
		{"unix reset", `{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1797811200"}`, 1, time.Unix(1797811200, 0), false},
		{"sentinel without error flag", `{"type":"result","subtype":"success","result":"Claude AI usage limit reached|1797811200"}`, 0, time.Unix(1797811200, 0), false},
		{"without reset", `{"type":"result","subtype":"success","is_error":true,"result":"USAGE LIMIT reached"}`, 0, time.Time{}, false},
		{"invalid reset", `{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|unknown"}`, 1, time.Time{}, false},
		{"api usage limit", `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","result":"You hit your 5-hour limit · out of usage credits"}`, 1, time.Time{}, false},
		{"normal result text", `{"type":"result","subtype":"success","result":"I documented the usage limit."}`, 0, time.Time{}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := script(t, emit(tt.exit, tt.result))
			_, err := a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if tt.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var quota *agents.QuotaError
			if !errors.Is(err, agents.ErrQuota) || !errors.As(err, &quota) {
				t.Fatalf("want quota error, got %v", err)
			}
			if !quota.ResumeAt.Equal(tt.want) {
				t.Fatalf("resume at %v, want %v", quota.ResumeAt, tt.want)
			}
		})
	}
}

func TestLoginRequiredResult(t *testing.T) {
	for _, tt := range []struct {
		name, result string
		login        bool
	}{
		{"not logged in", `{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key · Please run /login"}`, true},
		{"expired token", `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"OAuth token has expired. Please obtain a new token or refresh your existing token."}`, true},
		{"authentication error", `{"type":"result","subtype":"success","is_error":true,"api_error":"authentication_error","result":"API Error: 401"}`, true},
		{"other failure", `{"type":"result","subtype":"success","is_error":true,"result":"overloaded"}`, false},
		{"result text about login", `{"type":"result","subtype":"success","result":"I added a /login route."}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := script(t, emit(1, tt.result))
			_, err := a.Run(t.Context(), agents.Step{Workspace: t.TempDir(), Prompt: "p"}, nil)
			if got := errors.Is(err, agents.ErrLoginRequired); got != tt.login {
				t.Fatalf("login required = %t for %v, want %t", got, err, tt.login)
			}
		})
	}
}

// fixtureAgent returns an Agent whose executable replays one recorded run:
// it drains the prompt, prints the .jsonl to stdout and the .stderr to stderr,
// and exits with the code stored in the .exit file.
func fixtureAgent(t *testing.T, base string, exit int) *Agent {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	scriptBody := fmt.Sprintf("cat >/dev/null\ncat '%s.jsonl'\ncat '%s.stderr' >&2\nexit %d\n", base, base, exit)
	clitest.Write(t, path, scriptBody)
	a, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestReplayFixtures(t *testing.T) {
	const prefix = "testdata/claude/v2.1.353-"
	tests := []struct {
		name    string
		exit    int
		session string
		message string // Result.Message
		output  string // text that must reach Result.Output
		usage   agents.Usage
		kinds   map[agents.EventKind]int
		login   bool // the run reports a missing or expired login
	}{
		{
			name: "readonly-success", exit: 0, session: "00000000-0000-4000-8000-000000000001",
			message: "README.md\nnotes.txt", output: "[claude] result: success",
			usage: agents.Usage{Known: true, TokensIn: 44112, TokensOut: 60, Cached: 30840,
				Cost: agents.Cost{Known: true, MicroUSD: 113528}},
			kinds: map[agents.EventKind]int{agents.EventSession: 1, agents.EventToolCall: 1,
				agents.EventToolResult: 1, agents.EventMessage: 1, agents.EventUsage: 1},
		},
		{
			// The disallowed tools are absent from the session, so the model
			// looks for them with ToolSearch and answers in text.
			name: "denied-tool", exit: 0, session: "00000000-0000-4000-8000-000000000002",
			output: "[claude] result: success",
			usage: agents.Usage{Known: true, TokensIn: 43670, TokensOut: 453, Cached: 30812,
				Cost: agents.Cost{Known: true, MicroUSD: 118070}},
			kinds: map[agents.EventKind]int{agents.EventSession: 1, agents.EventToolCall: 1,
				agents.EventToolResult: 1, agents.EventMessage: 1, agents.EventUsage: 1},
		},
		{
			name: "read-outside", exit: 0, session: "00000000-0000-4000-8000-000000000003",
			output: "[claude] result: success",
			usage: agents.Usage{Known: true, TokensIn: 43611, TokensOut: 128, Cached: 32835,
				Cost: agents.Cost{Known: true, MicroUSD: 95319}},
			kinds: map[agents.EventKind]int{agents.EventSession: 1, agents.EventToolCall: 1,
				agents.EventToolResult: 1, agents.EventMessage: 1, agents.EventUsage: 1},
		},
		{
			name: "auth-failure", exit: 1, login: true, session: "00000000-0000-4000-8000-000000000004",
			message: "Not logged in · Please run /login", output: "failed: Not logged in · Please run /login (no_credential)",
			usage: agents.Usage{Known: true, Cost: agents.Cost{Known: true}},
			kinds: map[agents.EventKind]int{agents.EventSession: 1, agents.EventMessage: 1,
				agents.EventError: 1, agents.EventUsage: 1},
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
			step := agents.Step{Workspace: t.TempDir(), Prompt: "replay"}
			res, err := fixtureAgent(t, filepath.Join(replays, base), tt.exit).Run(context.Background(), step,
				func(e agents.Event) { kinds[e.Kind]++ })
			switch {
			case tt.login && !errors.Is(err, agents.ErrLoginRequired):
				t.Fatalf("err = %v, want login required", err)
			case !tt.login && err != nil:
				t.Fatalf("err = %v", err)
			}
			if res.ExitCode != tt.exit || res.SessionID != tt.session {
				t.Fatalf("exit %d session %q, want %d %q", res.ExitCode, res.SessionID, tt.exit, tt.session)
			}
			if tt.message != "" && res.Message != tt.message {
				t.Fatalf("message %q, want %q", res.Message, tt.message)
			}
			if res.Message == "" {
				t.Fatal("empty message")
			}
			mustContain(t, res.Output, tt.output)
			if res.Usage != tt.usage {
				t.Fatalf("usage %+v, want %+v", res.Usage, tt.usage)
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

func TestTextResetTimes(t *testing.T) {
	zone, err := time.LoadLocation("America/Montevideo")
	if err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 12, 21, 19, 0, 0, 0, zone)
	for _, tt := range []struct {
		name, result string
		want         time.Time
	}{
		{"later today", "You've hit your 5-hour limit · resets 9:50pm (America/Montevideo) · out of usage credits", time.Date(2026, 12, 21, 21, 50, 0, 0, zone)},
		{"tomorrow", "You've hit your 5-hour limit · resets 6am (America/Montevideo)", time.Date(2026, 12, 22, 6, 0, 0, 0, zone)},
		{"noon", "resets 12pm (America/Montevideo)", time.Date(2026, 12, 22, 12, 0, 0, 0, zone)},
		{"dated", "You've hit your weekly limit · resets Dec 27, 9am (America/Montevideo)", time.Date(2026, 12, 27, 9, 0, 0, 0, zone)},
		{"dated next year", "resets Jan 3, 9am (America/Montevideo)", time.Date(2027, 1, 3, 9, 0, 0, 0, zone)},
		{"dated just passed", "resets Dec 21, 6pm (America/Montevideo)", time.Date(2026, 12, 21, 18, 0, 0, 0, zone)},
		{"unknown zone", "resets 9:50pm (Nowhere/Land)", time.Time{}},
		{"no reset", "You've hit your 5-hour limit", time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := resultQuotaAt(tt.result, true, "usage_limit_reached", now)
			if q == nil {
				t.Fatal("want quota")
			}
			if !q.ResumeAt.Equal(tt.want) {
				t.Fatalf("resume at %v, want %v", q.ResumeAt, tt.want)
			}
		})
	}
	if q := resultQuotaAt("I fixed the limit check.", false, "", now); q != nil {
		t.Fatalf("plain result classified as quota: %+v", q)
	}
}

// The command sandbox blocks the socket of the daemon, so an agent that runs
// commands gets the tools from an MCP server.
func TestAgentToolsReachASandboxedStep(t *testing.T) {
	t.Parallel()
	step := agents.Step{
		Prompt: "x", Access: "edit_and_run", PathPrepend: []string{"/opt/bin"},
		Env: []string{"GOWORKER_SOCKET=/tmp/socket", "GOWORKER_AGENT_TOKEN_FILE=/tmp/token"},
	}
	got, err := withHubServer(step)
	if err != nil {
		t.Fatal(err)
	}
	want := []agents.MCPServer{{Name: "goworker", Command: "/opt/bin/goworker", Args: []string{"agent", "mcp"}, Env: step.Env}}
	if !reflect.DeepEqual(got.MCPServers, want) {
		t.Fatalf("servers = %+v", got.MCPServers)
	}
	argv, err := script(t, "exit 0").argv(got)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "mcp__goworker__*") || strings.Contains(joined, "Bash(goworker agent:*)") {
		t.Fatalf("argv = %s", joined)
	}

	step.PathPrepend = nil
	if _, err := withHubServer(step); err == nil {
		t.Fatal("a step without the directory of the command was accepted")
	}
	step.Access = "read_only"
	if got, err := withHubServer(step); err != nil || len(got.MCPServers) != 0 {
		t.Fatalf("read_only: %+v, %v", got.MCPServers, err)
	}
}

func TestMCPConfigReplacesTheOneOfAKilledRun(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "write.log")
	step := agents.Step{LogPath: log, MCPServers: []agents.MCPServer{{Name: "old", Command: "/bin/echo"}}}
	if _, err := writeMCPConfig(step); err != nil {
		t.Fatal(err)
	}
	step.MCPServers[0].Name = "new"
	path, err := writeMCPConfig(step)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"new"`) || strings.Contains(string(data), `"old"`) {
		t.Fatalf("config = %s, %v", data, err)
	}
}
