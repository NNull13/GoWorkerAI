package antigravity

import (
	"embed"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

//go:embed testdata
var testdata embed.FS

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
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			data, err := testdata.ReadFile("testdata/" + tt.name + ".jsonl")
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
			if (tt.failure == "") != (p.failure == "") || !strings.Contains(p.failure, tt.failure) {
				t.Fatalf("failure %q, want %q", p.failure, tt.failure)
			}
			if tt.name != "error" && (!p.usage.Known || p.usage.TokensIn == 0) {
				t.Fatalf("usage %+v message %q", p.usage, p.message)
			}
			tt.check(t, events)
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

func TestAGYErrorQuota(t *testing.T) {
	const fixture = `AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 3h44m31s.","status":"RESOURCE_EXHAUSTED","error_code":429,"code_kind":"http","retryable":true}`
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name, line string
		stderr     bool
		want       time.Time
	}{
		{"stdout", fixture, false, now.Add(3*time.Hour + 44*time.Minute + 31*time.Second)},
		{"stderr", fixture, true, now.Add(3*time.Hour + 44*time.Minute + 31*time.Second)},
		{"minutes and seconds", strings.ReplaceAll(fixture, "3h44m31s", "44m 31s"), true, now.Add(44*time.Minute + 31*time.Second)},
		{"hours", strings.ReplaceAll(fixture, "3h44m31s", "3h"), true, now.Add(3 * time.Hour)},
		{"invalid duration", strings.ReplaceAll(fixture, "3h44m31s", "99999999999999999999h"), true, time.Time{}},
		{"status only", `AGY_ERROR: {"status":"RESOURCE_EXHAUSTED"}`, false, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newParser("/workspace", nil)
			var stderr string
			if tt.stderr {
				stderr = tt.line
			} else {
				p.lines.Write([]byte(tt.line + "\n"))
				p.lines.Flush()
			}
			q := p.quotaError(stderr, now)
			if q == nil || !q.ResumeAt.Equal(tt.want) {
				t.Fatalf("quota %+v, want resume at %v", q, tt.want)
			}
		})
	}
}

func TestLoginError(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		login      bool
	}{
		{"not logged in", "Error: not logged in. Run `agy login`.", true},
		{"unauthenticated", `AGY_ERROR: {"status":"UNAUTHENTICATED","error_code":401}`, true},
		{"session expired", "Your session expired", true},
		{"ordinary error", "model refused", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := loginError(tt.text)
			if got := errors.Is(err, agents.ErrLoginRequired); got != tt.login {
				t.Fatalf("login required = %t for %v, want %t", got, err, tt.login)
			}
		})
	}
}

func TestDeniedReadDoesNotFail(t *testing.T) {
	var events []agents.Event
	p := newParser("/workspace", func(e agents.Event) { events = append(events, e) })
	stream := `{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","state":"DONE","tool_name":"read_file","tool_info":{"output":"contents"}}}
{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"ERROR","tool_name":"read_file","tool_info":{"error":{"message":"user denied permission for /workspace/.git/HEAD"}}}}
{"event":"result","result":{"status":"SUCCESS","response":"review complete","denied_actions":[{"action":"read_file"}]}}
`
	p.lines.Write([]byte(stream))
	p.lines.Flush()
	if !p.result || p.failure != "" || p.message != "review complete" {
		t.Fatalf("result=%v failure=%q message=%q", p.result, p.failure, p.message)
	}
	want(t, events, agents.EventToolResult, func(e agents.Event) bool { return strings.Contains(e.Text, ".git/HEAD") })
	want(t, events, agents.EventMessage, func(e agents.Event) bool { return strings.Contains(e.Text, "Warning: policy denied read") })
	if last := events[len(events)-1]; last.Kind != agents.EventMessage || last.Text != "review complete" {
		t.Fatalf("last event = %+v, want report after the warning", last)
	}
}

func TestEmptyResultAfterDeniedRead(t *testing.T) {
	data, err := testdata.ReadFile("testdata/empty-denied-read.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := newParser("/workspace", nil)
	p.lines.Write([]byte(`{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"I will review the changes."}}` + "\n"))
	p.lines.Write(data)
	p.lines.Flush()
	if !p.result || p.message != "" || p.failure != "" || p.emptyAfterDenied != "read_file" {
		t.Fatalf("result=%v message=%q failure=%q denied=%q", p.result, p.message, p.failure, p.emptyAfterDenied)
	}
}
