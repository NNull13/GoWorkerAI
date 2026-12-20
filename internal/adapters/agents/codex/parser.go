//go:build unix

package codex

import (
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

// parser reads the JSONL stream of codex exec --json. Only the
// thread/turn/item event schema is recognized; anything else is reported as
// message text and counted as unparsed.
type parser struct {
	lines     *process.Lines
	sink      func(runtime.AgentEvent)
	events    int
	bad       int
	completed bool
	failure   string
	message   string
	session   string
}

type event struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	ThreadID string `json:"thread_id"`
	Item     *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func newParser(sink func(runtime.AgentEvent)) *parser {
	p := &parser{sink: sink}
	p.lines = process.NewLines(p.line)
	return p
}

func (p *parser) emit(ev runtime.AgentEvent) {
	if p.sink != nil {
		p.sink(ev)
	}
}

func (p *parser) line(line []byte, tooLong bool) {
	if tooLong {
		p.bad++
		return
	}
	var ev event
	if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
		p.bad++
		p.emit(runtime.AgentEvent{Kind: runtime.EventMessage, Text: raw(line)})
		return
	}
	p.events++
	switch ev.Type {
	case "thread.started":
		if ev.ThreadID != "" {
			p.session = ev.ThreadID
			p.emit(runtime.AgentEvent{Kind: runtime.EventSession, SessionID: ev.ThreadID})
		}
	case "item.completed":
		if ev.Item != nil && ev.Item.Type == "agent_message" {
			p.message = ev.Item.Text
			p.emit(runtime.AgentEvent{Kind: runtime.EventMessage, Text: ev.Item.Text})
			return
		}
		p.emit(runtime.AgentEvent{Kind: runtime.EventMessage, Text: raw(line)})
	case "turn.started":
	case "turn.completed":
		p.completed, p.failure = true, ""
	case "turn.failed":
		p.completed, p.failure = false, "turn.failed"
		if ev.Error != nil && ev.Error.Message != "" {
			p.failure = ev.Error.Message
		}
		p.emit(runtime.AgentEvent{Kind: runtime.EventError, Text: p.failure})
	case "error":
		// T-004.2 decides whether "Reconnecting… n/5" errors and item.type
		// "error" items count as failures; today every error event does.
		p.failure = "error event"
		if ev.Message != "" {
			p.failure = ev.Message
		}
		p.emit(runtime.AgentEvent{Kind: runtime.EventError, Text: p.failure})
	default:
		p.emit(runtime.AgentEvent{Kind: runtime.EventMessage, Text: raw(line)})
	}
}

// raw returns line as event text, bounded so one event cannot carry a whole
// 256 KiB line.
func raw(line []byte) string {
	return process.Clip(string(line), process.TailLimit)
}

func (p *parser) ok() bool { return p.completed && p.failure == "" }

func (p *parser) status() string {
	switch {
	case p.ok():
		return "turn.completed"
	case p.failure != "":
		return "failed: " + process.Clip(p.failure, 300)
	}
	return fmt.Sprintf("missing turn.completed (%d events, %d unparsed lines)", p.events, p.bad)
}
