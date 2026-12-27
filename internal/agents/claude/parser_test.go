//go:build unix

package claude

import (
	"fmt"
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
	if len(evs) != 5 || !p.ok() {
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

func TestParseFieldOfAnotherType(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		wantOK  bool
		message string
		failure string
	}{
		{"usage count as text", `{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":"5","output_tokens":2}}`, true, "done", ""},
		{"usage count with a fraction", `{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":5.5,"output_tokens":2}}`, true, "done", ""},
		{"cost as text", `{"type":"result","subtype":"success","result":"done","total_cost_usd":"0.1"}`, true, "done", ""},
		{"api error as object", `{"type":"result","subtype":"success","result":"done","api_error":{"type":"overloaded"}}`, true, "done", ""},
		{"session as number", `{"type":"result","subtype":"success","result":"done","session_id":7}`, true, "done", ""},
		{"failure with api error as object", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom","api_error":{"type":"overloaded"}}`, false, "boom", "boom"},
		{"type itself of another type", `{"type":7,"result":"done"}`, false, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, _ := parse(tt.line)
			if p.usage.Known || p.ok() != tt.wantOK || p.message != tt.message || p.failure != tt.failure {
				t.Fatalf("ok=%t message=%q failure=%q bad=%d usage=%+v", p.ok(), p.message, p.failure, p.bad, p.usage)
			}
		})
	}
}

func TestParseLastMessageIsTheAnswer(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string
	}{
		{"nothing after the answer", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"report"}]}}`,
			`{"type":"result","subtype":"success","result":"report"}`,
		}, "report"},
		{"unknown event after the answer", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"report"}]}}`,
			`{"type":"future_event","x":1}`,
			`{"type":"result","subtype":"success","result":"report"}`,
		}, "report"},
		{"text that is not JSON after the answer", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"report"}]}}`,
			`warning: something on standard output`,
			`{"type":"result","subtype":"success","result":"report"}`,
		}, "report"},
		{"unknown lines after the result", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"report"}]}}`,
			`{"type":"result","subtype":"success","result":"report"}`,
			`{"type":"future_event","x":1}`,
			`bye`,
		}, "report"},
		{"failed result is not a message", []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"partial"}]}}`,
			`{"type":"result","subtype":"success","is_error":true,"result":"boom"}`,
		}, "partial"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, evs := parse(tt.lines...)
			last := ""
			for _, ev := range evs {
				if ev.Kind == agents.EventMessage {
					last = ev.Text
				}
			}
			if last != tt.want {
				t.Fatalf("last message %q, want %q", last, tt.want)
			}
		})
	}
}

func TestParseSandboxThatCannotStart(t *testing.T) {
	const blocked = "Exit code 1\nbwrap: Can't mount proc on /newroot/proc: Operation not permitted"
	bash := func(id, result string, failed bool) []string {
		return []string{
			fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{}}]}}`, id),
			fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":%t,"content":%q}]}}`, id, failed, result),
		}
	}
	for _, tt := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"no command ran", append(bash("a", blocked, true), bash("b", blocked, true)...), false},
		{"another command ran", append(bash("a", blocked, true), bash("b", "ok", false)...), true},
		{"a test failed", bash("a", "Exit code 1\nFAIL", true), true},
		{"a command shows the words", bash("a", "bwrap: from a log", false), true},
		{"no commands", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := parse(append(tt.lines, `{"type":"result","subtype":"success","result":"done"}`)...)
			if p.ok() != tt.want {
				t.Errorf("ok = %v, failure = %q", p.ok(), p.failure)
			}
			if !tt.want {
				mustContain(t, p.status(), "Can't mount proc")
			}
		})
	}
}
