//go:build unix

package claude

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func parse(lines ...string) (*parser, []agents.Event) {
	var evs []agents.Event
	p := newParser(func(e agents.Event) { evs = append(evs, e) })
	for _, l := range lines {
		p.lines.Write([]byte(l + "\n"))
	}
	p.lines.Flush()
	return p, evs
}

func TestParseToolFlow(t *testing.T) {
	p, evs := parse(
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"system","subtype":"thinking_tokens"}`,
		`{"type":"rate_limit_event"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":""},{"type":"tool_use","id":"t1","name":"Glob","input":{"pattern":"*"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"a\nb"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":[{"type":"text","text":"denied"},{"type":"text","text":"twice"}]}]}}`,
		`{"type":"user","message":{"content":"plain prompt echo"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]}}`,
		`{"type":"result","subtype":"success","result":"hello"}`,
	)
	want := []agents.Event{
		{Kind: agents.EventSession, SessionID: "s1"},
		{Kind: agents.EventToolCall, Tool: "Glob", CallID: "t1", Text: `{"pattern":"*"}`},
		{Kind: agents.EventToolResult, Tool: "Glob", CallID: "t1", Text: "a\nb"},
		{Kind: agents.EventToolResult, CallID: "t2", Text: "error: denied\ntwice"},
		{Kind: agents.EventMessage, Text: "hello"},
	}
	if len(evs) != len(want) {
		t.Fatalf("events %+v", evs)
	}
	for i := range want {
		if evs[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], want[i])
		}
	}
	if !p.ok() || p.message != "hello" {
		t.Fatalf("ok=%v message=%q", p.ok(), p.message)
	}
}

func TestParseUnknownAndMalformed(t *testing.T) {
	p, evs := parse(`{"type":"mystery","x":1}`, `not json`, `{"no":"type"}`)
	if len(evs) != 3 {
		t.Fatalf("events %+v", evs)
	}
	for _, e := range evs {
		if e.Kind != agents.EventMessage {
			t.Errorf("kind %s", e.Kind)
		}
	}
	if evs[0].Text != `{"type":"mystery","x":1}` || p.bad != 2 || p.events != 1 || p.ok() {
		t.Fatalf("bad=%d events=%d", p.bad, p.events)
	}
	mustContain(t, p.status(), "missing result")
}

func TestParseFailureResult(t *testing.T) {
	p, evs := parse(`{"type":"result","subtype":"error_max_turns","is_error":true}`)
	if p.ok() || len(evs) != 1 || evs[0].Kind != agents.EventError || evs[0].Text != "error_max_turns" {
		t.Fatalf("%+v ok=%v", evs, p.ok())
	}
	p, _ = parse(`{"type":"result","subtype":"error_during_execution"}`)
	if p.ok() {
		t.Fatal("non-success subtype counted as success")
	}
}

func TestParseOversizedAndBounded(t *testing.T) {
	big := strings.Repeat("x", 200<<10)
	huge := strings.Repeat("y", process.MaxLine+10)
	p, evs := parse(
		`{"type":"mystery","pad":"`+big+`"}`,
		big,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Read","input":{"pad":"`+big+`"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"`+big+`"}]}}`,
		huge,
		`{"type":"result","subtype":"success","result":"ok"}`,
	)
	if len(evs) != 4 || !p.ok() {
		t.Fatalf("%d events, ok=%v", len(evs), p.ok())
	}
	for i, e := range evs {
		if len(e.Text) > process.TailLimit {
			t.Errorf("event %d: %d bytes", i, len(e.Text))
		}
	}
	if p.bad < 2 {
		t.Fatalf("bad = %d, oversized line not counted", p.bad)
	}
}

func TestParseUsageCostBounds(t *testing.T) {
	p, _ := parse(`{"type":"result","subtype":"success","total_cost_usd":0.012345,"usage":{"input_tokens":10,"output_tokens":5}}`)
	if !p.usage.Cost.Known || p.usage.Cost.MicroUSD != 12345 {
		t.Fatalf("valid cost = %+v", p.usage.Cost)
	}
	for _, line := range []string{
		`{"type":"result","subtype":"success","total_cost_usd":-0.01,"usage":{"input_tokens":1,"output_tokens":1}}`,
		`{"type":"result","subtype":"success","total_cost_usd":1e30,"usage":{"input_tokens":1,"output_tokens":1}}`,
	} {
		p, _ := parse(line)
		if p.usage.Cost.Known || p.usage.Cost.MicroUSD != 0 {
			t.Fatalf("out-of-range cost accepted for %s: %+v", line, p.usage.Cost)
		}
	}
}

func TestMCPEvents(t *testing.T) {
	var events []agents.Event
	p := newParser(func(e agents.Event) { events = append(events, e) })
	p.lines.Write([]byte("{\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"mcp__srv__read\"}]}}\n"))
	p.lines.Write([]byte("{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"t\",\"content\":\"ok\"}]}}\n"))
	p.lines.Flush()
	if len(events) != 2 || events[0].Kind != agents.EventToolCall || events[1].Kind != agents.EventToolResult || events[0].Tool != "mcp__srv__read" || events[1].Tool != "mcp__srv__read" {
		t.Fatalf("events: %+v", events)
	}
}
