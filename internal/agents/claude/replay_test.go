//go:build unix

package claude

import (
	"context"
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
	path := filepath.Join(t.TempDir(), "claude")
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
	const prefix = "testdata/claude/v2.1.353-"
	tests := []struct {
		name    string
		exit    int
		session string
		message string // Result.Message
		output  string // text that must reach Result.Output
		usage   agents.Usage
		kinds   map[agents.EventKind]int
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
			name: "auth-failure", exit: 1, session: "00000000-0000-4000-8000-000000000004",
			message: "Not logged in · Please run /login", output: "failed: Not logged in · Please run /login (no_credential)",
			usage: agents.Usage{Known: true, Cost: agents.Cost{Known: true}},
			kinds: map[agents.EventKind]int{agents.EventSession: 1, agents.EventMessage: 1,
				agents.EventError: 1, agents.EventUsage: 1},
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
			step := agents.Step{Workspace: t.TempDir(), Prompt: "replay"}
			res, err := fixtureAgent(t, abs, tc.exit).Run(context.Background(), step,
				func(e agents.Event) { kinds[e.Kind]++ })
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if res.ExitCode != tc.exit || res.SessionID != tc.session {
				t.Fatalf("exit %d session %q, want %d %q", res.ExitCode, res.SessionID, tc.exit, tc.session)
			}
			if tc.message != "" && res.Message != tc.message {
				t.Fatalf("message %q, want %q", res.Message, tc.message)
			}
			if res.Message == "" {
				t.Fatal("empty message")
			}
			mustContain(t, res.Output, tc.output)
			if res.Usage != tc.usage {
				t.Fatalf("usage %+v, want %+v", res.Usage, tc.usage)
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
