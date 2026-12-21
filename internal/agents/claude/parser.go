//go:build unix

package claude

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
)

// parser reads the stream-json output of claude -p. Only the event schema
// seen in the recorded runs is recognized; anything else is reported as
// message text and counted as unparsed.
type parser struct {
	lines     *process.Lines
	sink      func(agents.Event)
	events    int
	bad       int
	result    bool // a result event arrived
	turnLimit bool
	failure   string
	quota     *agents.QuotaError
	message   string
	session   string
	usage     agents.Usage
	tools     map[string]string // tool_use id → tool name
}

type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Session string `json:"session_id"`
	Message *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	// result fields
	IsError    bool     `json:"is_error"`
	Result     string   `json:"result"`
	APIError   string   `json:"api_error"`
	TotalCost  *float64 `json:"total_cost_usd"`
	TokenUsage *struct {
		In            int64 `json:"input_tokens"`
		Out           int64 `json:"output_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func newParser(sink func(agents.Event)) *parser {
	p := &parser{sink: sink, tools: map[string]string{}}
	p.lines = process.NewLines(p.line)
	return p
}

func (p *parser) emit(ev agents.Event) {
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
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
		return
	}
	p.events++
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" && ev.Session != "" {
			p.session = ev.Session
			p.emit(agents.Event{Kind: agents.EventSession, SessionID: ev.Session})
		}
		// Other system events (thinking_tokens, ...) are progress noise.
	case "rate_limit_event":
	case "assistant", "user":
		p.blocks(ev)
	case "result":
		p.final(ev)
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
	}
}

func (p *parser) blocks(ev event) {
	if ev.Message == nil {
		return
	}
	var bs []block
	if json.Unmarshal(ev.Message.Content, &bs) != nil {
		return // a plain string content is the prompt echo, not output
	}
	for _, b := range bs {
		switch {
		case ev.Type == "assistant" && b.Type == "text" && b.Text != "":
			p.message = b.Text
			p.emit(agents.Event{Kind: agents.EventMessage, Text: b.Text})
		case ev.Type == "assistant" && b.Type == "tool_use":
			p.tools[b.ID] = b.Name
			p.emit(agents.Event{Kind: agents.EventToolCall, Tool: b.Name, CallID: b.ID, Text: raw(b.Input)})
		case ev.Type == "user" && b.Type == "tool_result":
			text := process.Clip(toolText(b.Content), process.TailLimit)
			if b.IsError {
				text = "error: " + text
			}
			p.emit(agents.Event{Kind: agents.EventToolResult, Tool: p.tools[b.ToolUseID], CallID: b.ToolUseID, Text: text})
		}
	}
}

// toolText flattens tool_result content, a string or a list of text blocks.
func toolText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var bs []block
	if json.Unmarshal(raw, &bs) != nil {
		return string(raw)
	}
	var out strings.Builder
	for _, b := range bs {
		if b.Text != "" {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(b.Text)
		}
	}
	return out.String()
}

func (p *parser) final(ev event) {
	p.result = true
	p.turnLimit = ev.Subtype == "error_max_turns"
	p.quota = resultQuota(ev.Result, ev.IsError)
	if ev.Result != "" {
		p.message = ev.Result
	}
	if ev.IsError || ev.Subtype != "success" || p.quota != nil {
		p.failure = ev.Result
		if p.failure == "" {
			p.failure = cmp.Or(ev.APIError, ev.Subtype, "result reported an error")
		}
		if ev.APIError != "" {
			p.failure += " (" + ev.APIError + ")"
		}
		p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
	}
	if u := ev.TokenUsage; u != nil {
		p.usage = agents.Usage{
			Known:     true,
			TokensIn:  u.In + u.CacheRead + u.CacheCreation, // Cached and creation tokens count as input
			TokensOut: u.Out,
			Cached:    u.CacheRead,
		}
		if ev.TotalCost != nil {
			if micro, ok := microUSD(*ev.TotalCost); ok {
				p.usage.Cost = agents.Cost{Known: true, MicroUSD: micro}
			}
		}
		p.emit(agents.Event{Kind: agents.EventUsage, Usage: p.usage})
	}
}

func resultQuota(result string, isError bool) *agents.QuotaError {
	message, reset, hasReset := strings.Cut(strings.TrimSpace(result), "|")
	explicit := hasReset && strings.EqualFold(message, "Claude AI usage limit reached")
	if !explicit && !(isError && strings.Contains(strings.ToLower(result), "usage limit")) {
		return nil
	}
	q := &agents.QuotaError{Message: process.Clip(result, 300)}
	if explicit {
		if seconds, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil && seconds > 0 {
			q.ResumeAt = time.Unix(seconds, 0)
		}
	}
	return q
}

func microUSD(usd float64) (int64, bool) {
	scaled := math.Round(usd * 1e6)
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled < 0 || scaled >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(scaled), true
}

// raw returns line as event text, bounded so one event cannot carry a whole
// 256 KiB line.
func raw[T ~[]byte](line T) string {
	return process.Clip(string(line), process.TailLimit)
}

func (p *parser) ok() bool { return p.result && p.failure == "" }

func (p *parser) status() string {
	switch {
	case p.ok():
		return "result: success"
	case p.failure != "":
		return "failed: " + process.Clip(p.failure, 300)
	}
	return fmt.Sprintf("missing result (%d events, %d unparsed lines)", p.events, p.bad)
}
