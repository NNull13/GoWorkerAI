package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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
