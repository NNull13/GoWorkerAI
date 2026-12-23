//go:build unix

package agents_test

import (
	"context"
	_ "embed"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/internal/agenttest"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func TestHelperProcess(_ *testing.T) { agenttest.Main() }

// harness builds the three agents the contract needs from one adapter: one
// that succeeds, one that runs until stopped, and one with large output.
type harness struct {
	ok, hang, big func(t *testing.T) agents.Agent
	events        int  // events the ok agent emits
	process       bool // runs a child process, so the raw log is capped
	noUsage       bool // reports no usage: no usage event and Usage.Known false
}

func mustCommand(t *testing.T, mode string) agents.Agent {
	t.Helper()
	a, err := command.New(agenttest.Argv(t, mode))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustCodex(t *testing.T, mode string) agents.Agent {
	t.Helper()
	a, err := codex.New(agenttest.FakeCodex(t, mode))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// mustClaude builds a Claude agent whose executable is a /bin/sh script: ok
// replays a recorded run, hang sleeps, big prints 2 MiB of lines.
func mustClaude(t *testing.T, mode string) agents.Agent {
	t.Helper()
	body := map[string]string{
		"ok":   "cat >/dev/null; cat '" + claudeFixture(t) + "'",
		"hang": "cat >/dev/null; exec sleep 60",
		"big":  "cat >/dev/null; yes xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx | head -c 2097152",
	}[mode]
	path := filepath.Join(t.TempDir(), "claude")
	clitest.Write(t, path, body)
	a, err := claude.New(path)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

//go:embed claude/testdata/claude/v2.1.353-readonly-success.jsonl
var claudeReplay []byte

func claudeFixture(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "replay.jsonl")
	if err := os.WriteFile(p, claudeReplay, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var harnesses = map[string]harness{
	agents.Fake: {
		events: len(fake.FullScript()),
		ok: func(*testing.T) agents.Agent {
			return fake.New(fake.Config{Events: fake.FullScript(), SessionID: "fake-session"})
		},
		hang: func(*testing.T) agents.Agent { return fake.New(fake.Config{Hang: true}) },
		big: func(*testing.T) agents.Agent {
			return fake.New(fake.Config{Message: strings.Repeat("x", 1<<20)})
		},
	},
	agents.Command: {
		events: 1, process: true, noUsage: true,
		ok:   func(t *testing.T) agents.Agent { return mustCommand(t, "echo") },
		hang: func(t *testing.T) agents.Agent { return mustCommand(t, "sleep") },
		big:  func(t *testing.T) agents.Agent { return mustCommand(t, "spam-big") },
	},
	claude.Name: {
		events: 5, process: true,
		ok:   func(t *testing.T) agents.Agent { return mustClaude(t, "ok") },
		hang: func(t *testing.T) agents.Agent { return mustClaude(t, "hang") },
		big:  func(t *testing.T) agents.Agent { return mustClaude(t, "big") },
	},
	agents.Codex: {
		events: 5, process: true,
		ok:   func(t *testing.T) agents.Agent { return mustCodex(t, "codex-ok") },
		hang: func(t *testing.T) agents.Agent { return mustCodex(t, "sleep") },
		big:  func(t *testing.T) agents.Agent { return mustCodex(t, "spam-big") },
	},
}

// TestContract runs the same expectations against every registered adapter.
func TestContract(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(harnesses)) {
		h, ok := harnesses[name]
		if !ok {
			t.Fatalf("adapter %q has no contract harness", name)
		}
		t.Run(name, func(t *testing.T) {
			t.Run("events and result", func(t *testing.T) { contractEvents(t, h, h.ok(t)) })
			t.Run("nil sink", func(t *testing.T) {
				if _, err := h.ok(t).Run(context.Background(), step(t), nil); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("canceled before start", func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				res, err := h.hang(t).Run(ctx, step(t), nil)
				if !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
					t.Fatalf("%+v, %v", res, err)
				}
			})
			t.Run("canceled while running", func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				time.AfterFunc(300*time.Millisecond, cancel)
				start := time.Now()
				_, err := h.hang(t).Run(ctx, step(t), nil)
				if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
					errors.Is(err, agents.ErrUncertain) {
					t.Fatalf("err = %v", err)
				}
				if d := time.Since(start); d > 10*time.Second {
					t.Fatalf("took %s", d)
				}
			})
			t.Run("timeout", func(t *testing.T) {
				s := step(t)
				s.Timeout = 300 * time.Millisecond
				_, err := h.hang(t).Run(context.Background(), s, nil)
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
					errors.Is(err, agents.ErrUncertain) {
					t.Fatalf("err = %v", err)
				}
			})
			t.Run("output limits", func(t *testing.T) {
				s := step(t)
				s.LogPath = filepath.Join(t.TempDir(), "run.log")
				events := 0
				res, _ := h.big(t).Run(context.Background(), s, func(agents.Event) { events++ })
				if res.Output == "" || len(res.Output) > process.OutputLimit || len(res.Message) > process.TailLimit {
					t.Fatalf("output %d bytes (limit %d), message %d bytes (limit %d)",
						len(res.Output), process.OutputLimit, len(res.Message), process.TailLimit)
				}
				info, err := os.Stat(s.LogPath)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o600 || info.Size() > process.DefaultLogLimit+512 {
					t.Fatalf("log mode %v, %d bytes", info.Mode().Perm(), info.Size())
				}
				if h.process {
					log, err := os.ReadFile(s.LogPath)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(log), "[log truncated]") {
						t.Fatal("capped log lacks the truncation marker")
					}
				}
			})
		})
	}
}

func step(t *testing.T) agents.Step {
	t.Helper()
	return agents.Step{Workspace: t.TempDir(), Prompt: "contract"}
}

func contractEvents(t *testing.T, h harness, a agents.Agent) {
	t.Helper()
	var (
		events   []agents.Event
		returned atomic.Bool
		late     atomic.Int32
		running  atomic.Int32
		overlap  atomic.Bool
	)
	sink := func(e agents.Event) {
		if returned.Load() {
			late.Add(1)
		}
		if running.Add(1) != 1 {
			overlap.Store(true)
		}
		events = append(events, e) // unsynchronized on purpose: the race detector checks serialization
		running.Add(-1)
	}
	res, err := a.Run(context.Background(), step(t), sink)
	returned.Store(true)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	time.Sleep(100 * time.Millisecond)
	if late.Load() != 0 || overlap.Load() {
		t.Fatalf("sink called after return (%d) or concurrently (%v)", late.Load(), overlap.Load())
	}
	if len(events) != h.events || res.Message == "" || res.Output == "" {
		t.Fatalf("%d events (want %d), message %q, output %q", len(events), h.events, res.Message, res.Output)
	}

	valid := []agents.EventKind{
		agents.EventMessage, agents.EventToolCall, agents.EventToolResult, agents.EventFileChange,
		agents.EventUsage, agents.EventError, agents.EventSession,
	}
	calls := map[string]bool{}
	sawOther, sawSession := false, false
	for _, e := range events {
		if !slices.Contains(valid, e.Kind) {
			t.Fatalf("unknown kind %q", e.Kind)
		}
		switch e.Kind {
		case agents.EventUsage:
			if h.noUsage && e.Usage.Known {
				t.Errorf("adapter reports no usage but emitted %+v", e.Usage)
			}
		case agents.EventSession:
			if sawOther {
				t.Errorf("session event after other events")
			}
			sawSession = sawSession || e.SessionID == res.SessionID
			continue
		case agents.EventToolCall:
			calls[e.CallID] = true
		case agents.EventToolResult:
			if !calls[e.CallID] {
				t.Errorf("tool_result %q without a tool_call", e.CallID)
			}
		}
		sawOther = true
	}
	if res.SessionID != "" && !sawSession {
		t.Errorf("session %q not announced by a session event", res.SessionID)
	}
	if h.noUsage && res.Usage.Known {
		t.Errorf("adapter reports no usage but returned %+v", res.Usage)
	}
	if u := res.Usage; !u.Known && (u != agents.Usage{}) {
		t.Errorf("unknown usage carries values: %+v", u)
	} else if !u.Cost.Known && u.Cost.MicroUSD != 0 {
		t.Errorf("unknown cost carries a value: %+v", u)
	}
}

func TestNewStepDoesNotResume(t *testing.T) {
	for _, name := range []string{agents.Codex, claude.Name} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			argsPath := filepath.Join(dir, "args")
			executable := filepath.Join(dir, name)
			body := "printf '%s\\n' \"$@\" > '" + argsPath + "'\ncat >/dev/null\n"
			if name == agents.Codex {
				body += "printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
			} else {
				body += "printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"done\"}'\n"
			}
			clitest.Write(t, executable, body)
			var a agents.Agent
			var err error
			if name == agents.Codex {
				a, err = codex.New(executable)
			} else {
				a, err = claude.New(executable)
			}
			if err != nil {
				t.Fatal(err)
			}
			s := step(t)
			s.Session = ""
			if _, err := a.Run(context.Background(), s, nil); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, arg := range strings.Split(string(data), "\n") {
				if arg == "resume" || arg == "--resume" || arg == "--continue" {
					t.Fatalf("unexpected resume argument %q", arg)
				}
			}
		})
	}
}
