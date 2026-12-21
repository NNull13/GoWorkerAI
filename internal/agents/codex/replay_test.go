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

	"github.com/NNull13/GoWorkerAI/internal/agents"
)

// fixtureAgent returns an Agent whose executable replays one recorded run:
// it drains the prompt, prints the .jsonl to stdout and the .stderr to stderr,
// and exits with the code stored in the .exit file.
func fixtureAgent(t *testing.T, base string, exit int) *Agent {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	script := fmt.Sprintf("#!/bin/sh\ncat >/dev/null\ncat '%s.jsonl'\ncat '%s.stderr' >&2\nexit %d\n", base, base, exit)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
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
			name: "auth-failure", exit: 1, session: "01a29117-1371-7fd3-b36b-ceb4927e7ec4",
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
			} else if err != nil {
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
