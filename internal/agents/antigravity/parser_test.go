package antigravity

import (
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestReplay feeds streams recorded from agy 1.6.1 through the parser.
func TestReplay(t *testing.T) {
	cases := []struct {
		name    string
		failure string // substring of the expected failure, empty for success
		check   func(t *testing.T, events []agents.Event)
	}{
		{"success", "", func(t *testing.T, ev []agents.Event) {
			want(t, ev, agents.EventToolResult, func(e agents.Event) bool { return e.Tool == "read_file" })
			want(t, ev, agents.EventToolResult, func(e agents.Event) bool {
				return e.Tool == "write_file" && strings.Contains(e.Text, "operation not permitted")
			})
			for _, e := range ev {
				if e.Kind == agents.EventFileChange || e.Kind == agents.EventError {
					t.Fatalf("unexpected %+v", e)
				}
			}
		}},
		{"edit", "", func(t *testing.T, ev []agents.Event) {
			want(t, ev, agents.EventFileChange, func(e agents.Event) bool { return e.Path == "notes.txt" })
		}},
		{"denied", "policy blocked actions: write_file", func(t *testing.T, ev []agents.Event) {
			want(t, ev, agents.EventFileChange, func(e agents.Event) bool { return e.Path == "inside.txt" })
			want(t, ev, agents.EventToolResult, func(e agents.Event) bool { return strings.Contains(e.Text, "user denied permission") })
		}},
		{"error", "missing the", func(t *testing.T, ev []agents.Event) {
			want(t, ev, agents.EventError, func(agents.Event) bool { return true })
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", c.name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var events []agents.Event
			p := newParser("/workspace", func(e agents.Event) { events = append(events, e) })
			p.lines.Write(data)
			p.lines.Flush()
			if !p.result || p.session != "session-1" {
				t.Fatalf("result %t session %q", p.result, p.session)
			}
			if (c.failure == "") != (p.failure == "") || !strings.Contains(p.failure, c.failure) {
				t.Fatalf("failure %q, want %q", p.failure, c.failure)
			}
			if c.name != "error" && (!p.usage.Known || p.usage.TokensIn == 0) {
				t.Fatalf("usage %+v message %q", p.usage, p.message)
			}
			c.check(t, events)
		})
	}
}
func want(t *testing.T, events []agents.Event, kind agents.EventKind, match func(agents.Event) bool) {
	t.Helper()
	for _, e := range events {
		if e.Kind == kind && match(e) {
			return
		}
	}
	t.Fatalf("no %s event matched in %+v", kind, events)
}
func TestQuota(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := quota("RESOURCE_EXHAUSTED Resets in 2h 42m", now)
	if q == nil || !q.ResumeAt.Equal(now.Add(2*time.Hour+42*time.Minute)) {
		t.Fatal(q)
	}
	if quota("ordinary error", now) != nil {
		t.Fatal("false quota")
	}
	if q = quota("Individual quota reached", now); q == nil || !q.ResumeAt.IsZero() {
		t.Fatal(q)
	}
}
func TestUnknown(t *testing.T) {
	var got string
	p := newParser("/workspace", func(e agents.Event) { got = e.Text })
	p.lines.Write([]byte("not json\n"))
	if !strings.Contains(got, "not json") {
		t.Fatal(got)
	}
}
