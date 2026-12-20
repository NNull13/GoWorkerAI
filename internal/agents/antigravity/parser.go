package antigravity

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
)

type parser struct {
	lines                                *process.Lines
	sink                                 func(agents.Event)
	workspace, session, message, failure string
	usage                                agents.Usage
	result                               bool
	calls                                map[string]bool
}
type streamEvent struct {
	Event        string          `json:"event"`
	Conversation string          `json:"conversation_id"`
	StepType     string          `json:"step_type"`
	State        string          `json:"state"`
	Index        json.RawMessage `json:"step_index"`
	Text         string          `json:"text"`
	Content      string          `json:"content"`
	Tool         string          `json:"tool_name"`
	ToolInfo     struct {
		Parameters map[string]any `json:"parameters"`
		Error      string         `json:"error"`
	} `json:"tool_info"`
	Status   string          `json:"status"`
	Response string          `json:"response"`
	Error    json.RawMessage `json:"error"`
	Denied   json.RawMessage `json:"denied_actions"`
	Usage    *struct {
		In       int64 `json:"input_tokens"`
		Out      int64 `json:"output_tokens"`
		Thinking int64 `json:"thinking_tokens"`
		Cached   int64 `json:"cache_read_tokens"`
	} `json:"usage"`
}

func newParser(ws string, sink func(agents.Event)) *parser {
	p := &parser{workspace: ws, sink: sink, calls: map[string]bool{}}
	p.lines = process.NewLines(p.line)
	return p
}
func (p *parser) emit(e agents.Event) {
	if p.sink != nil {
		p.sink(e)
	}
}
func (p *parser) line(b []byte, long bool) {
	if long {
		return
	}
	var e streamEvent
	if json.Unmarshal(b, &e) != nil || e.Event == "" {
		p.emit(agents.Event{Kind: agents.EventMessage, Text: process.Clip(string(b), process.TailLimit)})
		return
	}
	switch e.Event {
	case "init":
		if e.Conversation != "" {
			p.session = e.Conversation
			p.emit(agents.Event{Kind: agents.EventSession, SessionID: p.session})
		}
	case "step_update":
		text := e.Text
		if text == "" {
			text = e.Content
		}
		if e.StepType == "agent_response" && text != "" {
			p.message = text
			p.emit(agents.Event{Kind: agents.EventMessage, Text: text})
		}
		if e.StepType == "error_message" || e.State == "ERROR" {
			text = cmpText(text, e.ToolInfo.Error)
			p.emit(agents.Event{Kind: agents.EventError, Text: text})
		}
		if e.StepType == "tool" {
			id := string(e.Index)
			if id == "" {
				id = "0"
			}
			if !p.calls[id] {
				p.calls[id] = true
				raw, _ := json.Marshal(e.ToolInfo.Parameters)
				p.emit(agents.Event{Kind: agents.EventToolCall, Tool: e.Tool, CallID: id, Text: string(raw)})
			}
			if e.State == "DONE" || e.State == "ERROR" {
				p.emit(agents.Event{Kind: agents.EventToolResult, Tool: e.Tool, CallID: id, Text: e.ToolInfo.Error})
				if e.State == "DONE" && (strings.Contains(e.Tool, "write") || strings.Contains(e.Tool, "edit")) {
					if path, ok := e.ToolInfo.Parameters["Path"].(string); ok {
						if rel, err := filepath.Rel(p.workspace, path); err == nil && inside(path, p.workspace) {
							p.emit(agents.Event{Kind: agents.EventFileChange, Path: rel, Change: "modified"})
						}
					}
				}
			}
		}
	case "result":
		p.result = true
		if e.Response != "" {
			p.message = e.Response
		}
		if e.Status == "ERROR" {
			p.failure = cmpText(jsonText(e.Error), "result reported an error")
			p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
		}
		if len(e.Denied) > 0 && string(e.Denied) != "null" && string(e.Denied) != "[]" {
			p.failure = "policy blocked actions: " + string(e.Denied)
			p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
		}
		if u := e.Usage; u != nil {
			p.usage = agents.Usage{Known: true, TokensIn: u.In, TokensOut: u.Out, Cached: u.Cached, Reasoning: u.Thinking}
			p.emit(agents.Event{Kind: agents.EventUsage, Usage: p.usage})
		}
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: process.Clip(string(b), process.TailLimit)})
	}
}
func cmpText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func jsonText(b json.RawMessage) string {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	if string(b) == "null" {
		return ""
	}
	return string(b)
}

var resetPattern = regexp.MustCompile(`(?i)resets in\s+(?:(\d+)h\s*)?(?:(\d+)m)?`)

func quota(text string, now time.Time) *agents.QuotaError {
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "resource_exhausted") && !strings.Contains(lower, "429") && !strings.Contains(lower, "quota reached") && !strings.Contains(lower, "usage limit reached") {
		return nil
	}
	q := &agents.QuotaError{Message: process.Clip(strings.TrimSpace(text), 300)}
	m := resetPattern.FindStringSubmatch(text)
	if len(m) > 0 && (m[1] != "" || m[2] != "") {
		h, _ := strconv.Atoi(m[1])
		min, _ := strconv.Atoi(m[2])
		q.ResumeAt = now.Add(time.Duration(h)*time.Hour + time.Duration(min)*time.Minute)
	}
	return q
}
