//go:build unix

package codex

import (
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func TestRawMessagesAreBounded(t *testing.T) {
	big := strings.Repeat("x", 200<<10)
	lines := []string{
		`{"type":"item.started","pad":"` + big + `"}`,
		`{"type":"item.completed","item":{"type":"web_search","pad":"` + big + `"}}`,
		big,
	}
	var evs []agents.Event
	p := newParser(func(e agents.Event) { evs = append(evs, e) })
	for _, l := range lines {
		p.lines.Write([]byte(l + "\n"))
	}
	p.lines.Flush()
	if len(evs) != len(lines) {
		t.Fatalf("got %d events, want %d", len(evs), len(lines))
	}
	for i, e := range evs {
		if e.Kind != agents.EventMessage || len(e.Text) > process.TailLimit {
			t.Errorf("event %d: kind %s, %d bytes", i, e.Kind, len(e.Text))
		}
	}
}

func feed(p *parser, lines ...string) {
	for _, l := range lines {
		p.lines.Write([]byte(l + "\n"))
	}
	p.lines.Flush()
}

func TestTransientErrorBeforeCompletionDoesNotFail(t *testing.T) {
	p := newParser(nil)
	feed(p,
		`{"type":"error","message":"Reconnecting… 1/5"}`,
		`{"type":"error","message":"Reconnecting… 2/5"}`,
		`{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":2}}`)
	if !p.ok() {
		t.Fatalf("run failed: %s", p.status())
	}
}

func TestCompletionWithAFieldOfAnotherType(t *testing.T) {
	p := newParser(nil)
	feed(p, `{"type":"turn.completed","usage":{"input_tokens":"3","output_tokens":2}}`)
	if !p.ok() || p.usage.Known {
		t.Fatalf("status %q, usage %+v, want a finished run without usage", p.status(), p.usage)
	}
}

func TestErrorWithoutCompletionFails(t *testing.T) {
	p := newParser(nil)
	feed(p, `{"type":"error","message":"Reconnecting… 5/5"}`)
	if p.ok() || !strings.Contains(p.status(), "Reconnecting… 5/5") {
		t.Fatalf("status %q", p.status())
	}
	p = newParser(nil)
	feed(p, `{"type":"turn.completed"}`, `{"type":"turn.failed","error":{"message":"boom"}}`)
	if p.ok() {
		t.Fatal("turn.failed after turn.completed passed")
	}
}

func TestCommandAndFileItems(t *testing.T) {
	var evs []agents.Event
	p := newParser(func(e agents.Event) { evs = append(evs, e) })
	feed(p,
		`{"type":"item.started","item":{"id":"a","type":"agent_message","text":"x"}}`,
		`{"type":"item.started","item":{"id":"c1","type":"command_execution","command":"ls","exit_code":null}}`,
		`{"type":"item.completed","item":{"id":"c1","type":"command_execution","command":"ls","aggregated_output":"out\n","exit_code":2}}`,
		`{"type":"item.completed","item":{"id":"c2","type":"command_execution"}}`,
		`{"type":"item.completed","item":{"id":"f","type":"file_change","path":"a.go","kind":"add"}}`,
		`{"type":"item.completed","item":{"id":"w","type":"web_search"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3,"reasoning_output_tokens":1}}`)
	want := []agents.Event{
		{Kind: agents.EventToolCall, Tool: "command", CallID: "c1", Text: "ls"},
		{Kind: agents.EventToolResult, Tool: "command", CallID: "c1", Text: "exit 2\nout\n"},
		{Kind: agents.EventToolResult, Tool: "command", CallID: "c2", Text: "exit unknown"},
		{Kind: agents.EventFileChange, Path: "a.go", Change: "created"},
	}
	if len(evs) != 6 {
		t.Fatalf("events %+v", evs)
	}
	for i, w := range want {
		if evs[i] != w {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], w)
		}
	}
	if evs[4].Kind != agents.EventMessage {
		t.Errorf("unknown item = %+v", evs[4])
	}
	u := agents.Usage{Known: true, TokensIn: 10, Cached: 4, TokensOut: 3, Reasoning: 1}
	if evs[5].Kind != agents.EventUsage || evs[5].Usage != u || p.usage != u {
		t.Errorf("usage %+v / %+v", evs[5], p.usage)
	}
}

func TestCommandOutputIsBounded(t *testing.T) {
	var evs []agents.Event
	p := newParser(func(e agents.Event) { evs = append(evs, e) })
	big := strings.Repeat("y", 100<<10)
	feed(p, `{"type":"item.completed","item":{"id":"c","type":"command_execution","aggregated_output":"`+big+`","exit_code":0}}`)
	if len(evs) != 1 || evs[0].Kind != agents.EventToolResult || len(evs[0].Text) > process.TailLimit {
		t.Fatalf("events %d, first %d bytes", len(evs), len(evs[0].Text))
	}
}

func TestMCPEvents(t *testing.T) {
	var events []agents.Event
	p := newParser(func(e agents.Event) { events = append(events, e) })
	feed(p, `{"type":"item.started","item":{"id":"1","type":"mcp_tool_call","server":"srv","tool":"read"}}`, `{"type":"item.completed","item":{"id":"1","type":"mcp_tool_call","server":"srv","tool":"read"}}`)
	if len(events) != 2 || events[0].Kind != agents.EventToolCall || events[1].Kind != agents.EventToolResult || events[0].Tool != "srv.read" || events[1].Tool != "srv.read" {
		t.Fatalf("events: %+v", events)
	}
}

func TestQuotaResetWordings(t *testing.T) {
	now := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.Local)
	const limit = "You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or "
	for _, tc := range []struct {
		name, message string
		want          time.Time
	}{
		{"later today", limit + "try again at 3:04 PM.", time.Date(2026, time.December, 21, 15, 4, 0, 0, time.Local)},
		{"later today lowercase", limit + "try again at 11:30 pm.", time.Date(2026, time.December, 21, 23, 30, 0, 0, time.Local)},
		{"earlier today", limit + "try again at 9:15 AM.", time.Date(2026, time.December, 21, 9, 15, 0, 0, time.Local)},
		{"another day", limit + "try again at Dec 24th, 2026 1:07 PM.", time.Date(2026, time.December, 24, 13, 7, 0, 0, time.Local)},
		{"past date", limit + "try again at Jan 2nd, 2020 1:07 PM.", time.Date(2020, time.January, 2, 13, 7, 0, 0, time.Local)},
		{"impossible time", limit + "try again at 13:99 PM.", time.Time{}},
		{"no time", limit + "try again later.", time.Time{}},
		{"redacted", limit + "try again at <RESET_TIME>.", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newParser(nil)
			p.now = func() time.Time { return now }
			feed(p, `{"type":"turn.failed","error":{"message":"`+tc.message+`"}}`)
			if p.quota == nil || !p.quota.ResumeAt.Equal(tc.want) {
				t.Fatalf("quota %+v, want resume at %v", p.quota, tc.want)
			}
		})
	}
}
