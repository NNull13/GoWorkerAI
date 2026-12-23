package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestPoliciesAndArgv(t *testing.T) {
	for _, p := range Policies() {
		t.Run(p.Access+map[bool]string{true: "-network", false: "-offline"}[p.Network], func(t *testing.T) {
			flags, err := Flags(p.Access, p.Network)
			if err != nil {
				t.Fatal(err)
			}
			args, err := (&Agent{}).argv(agents.Step{Prompt: "secret", Model: "model", Access: p.Access, Network: p.Network}, "/workspace", "/home/test", "/tmp/attempt", "/home/test/.local/bin/agy")
			if err != nil {
				t.Fatal(err)
			}
			if args[0] != "/usr/bin/sandbox-exec" || args[1] != "-p" || args[2] != profile(p.Access, "/home/test/.local/bin/agy", "/home/test") || strings.Contains(strings.Join(args, " "), "secret") {
				t.Fatal(args)
			}
			if !strings.Contains(strings.Join(flags, " "), "call_mcp_tool") {
				t.Fatal(flags)
			}
			if (p.Access == workflows.AccessReadOnly) == strings.Contains(args[2], "(allow file-write*\n  (subpath (param \"WORKSPACE\"))") {
				t.Fatal(args[2])
			}
			if (p.Access == workflows.AccessEditAndRun) != strings.Contains(args[2], "pseudo-tty") {
				t.Fatal(args[2])
			}
		})
	}
	if _, err := Flags(workflows.AccessEditAndRun, false); err == nil {
		t.Fatal("offline commands accepted")
	}
	if _, err := Flags("invalid", true); err == nil {
		t.Fatal("invalid access accepted")
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(promptMessage("hello")), &v); err != nil || v["event"] != "user" {
		t.Fatal(v, err)
	}
	if m := promptMessage("hello"); !strings.Contains(m, `"content":"hello"`) || !strings.HasSuffix(m, "\n") {
		t.Fatal(m)
	}
	if flags, _ := Flags(workflows.AccessReadOnly, true); !strings.Contains(strings.Join(flags, " "), `"mcp(*)","run_command","command(*)"`) {
		t.Fatal(flags)
	}
	// agy's web search cannot be removed, so network: false is refused at every level.
	for _, access := range []string{workflows.AccessReadOnly, workflows.AccessEdit, workflows.AccessEditAndRun} {
		if _, err := Flags(access, false); err == nil {
			t.Fatalf("%s with network false accepted", access)
		}
	}
	if flags, _ := Flags(workflows.AccessEditAndRun, true); !strings.Contains(strings.Join(flags, " "), `"allow":["command(*)"]`) {
		t.Fatal(flags)
	}
	if runtime.GOOS != "darwin" {
		if _, err := New(""); err == nil {
			t.Fatal("non-macOS accepted")
		}
	}
	if !inside("/tmp/a", "/tmp") || inside("/tmp-other/a", "/tmp") {
		t.Fatal("path containment")
	}
}

func TestRefusesTemporaryWorkspace(t *testing.T) {
	a := &Agent{}
	_, err := a.Run(context.Background(), agents.Step{Workspace: t.TempDir(), Prompt: "hello"}, nil)
	if err == nil || !strings.Contains(err.Error(), "system temporary directory") {
		t.Fatalf("got %v", err)
	}
}

func TestRunTurnsAfterDeniedRead(t *testing.T) {
	const script = `
read -r prompt
printf '%s\n' "$prompt" >> prompts
if [ -f started ]; then
    [ "$#" -eq 2 ] && [ "$1" = "--conversation" ] && [ "$2" = "review-id" ] || exit 8
    cat retry
else
    if [ -s expected-session ]; then
        [ "$#" -eq 2 ] && [ "$1" = "--conversation" ] && [ "$2" = "$(cat expected-session)" ] || exit 9
    else
        [ "$#" -eq 0 ] || exit 9
    fi
    touch started
    cat initial
fi
`
	denied, err := testdata.ReadFile("testdata/empty-denied-read.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const initSession = `{"event":"init","conversation_id":"review-id"}` + "\n"
	const report = `{"event":"result","result":{"status":"SUCCESS","response":"final report","usage":{"input_tokens":7}}}` + "\n"
	withUsage := strings.Replace(string(denied), `"denied_actions":`, `"usage":{"input_tokens":3},"denied_actions":`, 1)
	for _, tc := range []struct {
		name, initial, retry, access, session, wantError string
		cancel                                           bool
		turns                                            int
		tokens                                           int64
	}{
		{name: "recovered", initial: initSession + withUsage, retry: report, turns: 2, tokens: 10},
		{name: "still empty", initial: initSession + string(denied), retry: string(denied), turns: 2, wantError: "antigravity: empty response after denied actions: read_file"},
		{name: "missing session", initial: string(denied), turns: 1, wantError: "no usable conversation ID"},
		{name: "explicit session", initial: string(denied), retry: report, session: "review-id", turns: 2, tokens: 7},
		{name: "cancelled", initial: initSession + string(denied), cancel: true, turns: 1},
		{name: "editable successful", initial: report, access: workflows.AccessEdit, turns: 1, tokens: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for file, data := range map[string]string{"agy": script, "initial": tc.initial, "retry": tc.retry, "expected-session": tc.session} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			logPath := filepath.Join(dir, "run.log")
			log, err := process.OpenLog(logPath, 0)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var lastMessage string
			var usage agents.Usage
			step := agents.Step{Access: tc.access, Session: tc.session, Prompt: "Original review", Timeout: 5 * time.Second}
			spec := process.Spec{Argv: []string{"/bin/sh", "agy"}, Dir: dir}
			res, err := runTurns(ctx, step, spec, log, func(e agents.Event) {
				if e.Kind == agents.EventUsage {
					usage = e.Usage
				}
				if e.Kind == agents.EventMessage {
					lastMessage = e.Text
					if tc.cancel {
						cancel()
					}
				}
			})
			switch {
			case tc.cancel:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want cancellation", err)
				}
			case tc.wantError != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want %q", err, tc.wantError)
				}
			default:
				if err != nil || res.ExitCode != 0 || res.Message != "final report" || lastMessage != res.Message || res.Usage.TokensIn != tc.tokens || res.Usage != usage {
					t.Fatalf("result = %+v, last message = %q, error = %v", res, lastMessage, err)
				}
			}
			prompts, err := os.ReadFile(filepath.Join(dir, "prompts"))
			if err != nil {
				t.Fatal(err)
			}
			first := step.Prompt
			if tc.access == "" {
				first = readOnlyPreamble + "\n\n" + first
			}
			expected := promptMessage(first)
			if tc.turns == 2 {
				expected += promptMessage(reportOnlyPrompt)
			}
			if string(prompts) != expected {
				t.Fatalf("prompts = %q, want %q", prompts, expected)
			}
			if tc.turns == 2 {
				raw, err := os.ReadFile(logPath)
				if err != nil || !strings.Contains(string(raw), `"--conversation" "review-id"`) || strings.Count(string(raw), `"event":"result"`) != 2 {
					t.Fatalf("raw log = %q, error = %v", raw, err)
				}
			}
		})
	}
}

// TestLive runs one real agy turn through the sandbox. It never runs by
// default: set GOWORKER_AGY_LIVE=1 and describe the step with GOWORKER_AGY_*.
func TestLive(t *testing.T) {
	if os.Getenv("GOWORKER_AGY_LIVE") != "1" {
		t.Skip("set GOWORKER_AGY_LIVE=1 to run a real agy turn")
	}
	a, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	step := agents.Step{
		Workspace: os.Getenv("GOWORKER_AGY_WORKSPACE"),
		Prompt:    os.Getenv("GOWORKER_AGY_PROMPT"),
		Model:     "gemini-4-hydrogen-low",
		Access:    os.Getenv("GOWORKER_AGY_ACCESS"),
		Network:   os.Getenv("GOWORKER_AGY_NETWORK") == "1",
		LogPath:   os.Getenv("GOWORKER_AGY_LOG"),
		Timeout:   120 * time.Second,
	}
	res, err := a.Run(context.Background(), step, func(e agents.Event) { t.Logf("event %+v", e) })
	t.Logf("result %+v err %v", res, err)
}

func TestOddAnswers(t *testing.T) {
	const initLine = `{"event":"init","conversation_id":"c1"}` + "\n"
	const success = `{"event":"result","result":{"status":"SUCCESS","response":"the report","usage":{"input_tokens":4,"output_tokens":2}}}` + "\n"
	const retryable = `AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 1h.","status":"RESOURCE_EXHAUSTED","error_code":429,"retryable":true}` + "\n"
	used := agents.Usage{Known: true, TokensIn: 4, TokensOut: 2}
	huge := `{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","state":"DONE","tool_name":"read_file","tool_info":{"output":"` + strings.Repeat("z", 3<<20) + `"}}}` + "\n"
	for _, tc := range []struct {
		name, stdout, stderr string
		exit                 int
		wantErr, wantIs      error
		wantText             string
		message              string
		usage                agents.Usage
	}{
		{name: "empty answer", wantText: "missing result"},
		{name: "cut in the middle", stdout: initLine + success[:60], wantText: "missing result"},
		{name: "line of megabytes", stdout: initLine + huge + success, message: "the report", usage: used},
		{name: "unknown kinds and fields", stdout: `{"event":"future","x":1}` + "\n" + `{"event":"step_update","new":1,"step_update":{"step_index":1,"step_type":"hologram","new":[1]}}` + "\n" + success, message: "the report", usage: used},
		{name: "new field of another type in result", stdout: initLine + `{"event":"result","result":{"status":"SUCCESS","response":"x","usage":{"input_tokens":"4"}}}` + "\n", wantText: "missing result"},
		{name: "error then success", stdout: retryable + success, message: "the report", usage: used},
		{name: "warning on stderr", stdout: success, stderr: "warning: retried request 4291 after 429ms; RESOURCE_EXHAUSTED cache\n", message: "the report", usage: used},
		{name: "answer with failing exit", stdout: success, exit: 5, message: "the report", usage: used},
		{name: "usage unknown", stdout: `{"event":"result","result":{"status":"SUCCESS","response":"the report"}}` + "\n", message: "the report"},
		{name: "quota without answer", stderr: retryable, exit: 1, wantIs: agents.ErrQuota},
		{name: "quota in an error result", stdout: `{"event":"result","result":{"status":"ERROR","error":"RESOURCE_EXHAUSTED: quota reached"}}` + "\n", wantIs: agents.ErrQuota},
		{name: "signed out", stderr: "Error: not logged in. Run `agy login`.\n", exit: 1, wantIs: agents.ErrLoginRequired},
		{name: "model refused", stderr: "unknown model \"nope\"\n", exit: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for file, data := range map[string]string{"stdout": tc.stdout, "stderr": tc.stderr} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := "cat >/dev/null\ncat stdout\ncat stderr >&2\nexit " + strconv.Itoa(tc.exit) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			log, err := process.OpenLog(filepath.Join(dir, "run.log"), 0)
			if err != nil {
				t.Fatal(err)
			}
			step := agents.Step{Access: workflows.AccessEdit, Prompt: "p", Timeout: 5 * time.Second}
			res, err := runTurns(t.Context(), step, process.Spec{Argv: []string{"/bin/sh", "agy"}, Dir: dir}, log, nil)
			switch {
			case tc.wantIs != nil:
				if !errors.Is(err, tc.wantIs) {
					t.Fatalf("err = %v, want %v", err, tc.wantIs)
				}
			case tc.wantText != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantText) {
					t.Fatalf("err = %v, want %q", err, tc.wantText)
				}
			case err != nil:
				t.Fatalf("err = %v", err)
			}
			if res.Message != tc.message || res.Usage != tc.usage || (tc.wantIs == nil && tc.wantText == "" && res.ExitCode != tc.exit) {
				t.Fatalf("exit %d message %q usage %+v, want %d %q %+v", res.ExitCode, res.Message, res.Usage, tc.exit, tc.message, tc.usage)
			}
		})
	}
}
