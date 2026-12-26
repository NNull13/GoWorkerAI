//go:build unix

package claude

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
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
	login     error
	message   string
	sent      string // text of the last message event emitted
	session   string
	usage     agents.Usage
	tools     map[string]string // tool_use id → tool name
	shellRan  bool              // a Bash command started
	noShell   string            // why the sandbox started none so far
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
	if ev.Kind == agents.EventMessage {
		p.sent = ev.Text
	}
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
	ok, exact := agents.DecodeEvent(line, &ev)
	if !ok || ev.Type == "" {
		p.bad++
		p.unknown(line)
		return
	}
	p.events++
	if !exact {
		ev.TokenUsage = nil // unknown is better than a wrong number
	}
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
		p.unknown(line)
	}
}

// unknown shows a line this parser does not understand as a message. After the
// result it is dropped: the hub reads the report from the last message.
func (p *parser) unknown(line []byte) {
	if !p.result {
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
			if p.tools[b.ToolUseID] == "Bash" {
				if reason := sandboxFailure(text); b.IsError && reason != "" {
					p.noShell = reason
				} else {
					p.shellRan = true
				}
			}
			if b.IsError {
				text = "error: " + text
			}
			p.emit(agents.Event{Kind: agents.EventToolResult, Tool: p.tools[b.ToolUseID], CallID: b.ToolUseID, Text: text})
		}
	}
}

// sandboxFailure returns what bubblewrap says when it cannot start a command,
// as in a container that does not allow it, or "".
func sandboxFailure(text string) string {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "bwrap: ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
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
	p.quota = resultQuota(ev.Result, ev.IsError, ev.APIError)
	p.login = nil
	if ev.IsError && p.quota == nil && agents.ContainsAny(ev.Result+" "+ev.APIError, loginMarkers) {
		p.login = agents.LoginRequired(ev.Result)
	}
	if ev.Result != "" {
		p.message = ev.Result
		// An unknown line between the last answer and the result would stand in
		// for the answer as the last message.
		if !ev.IsError && ev.Result != p.sent {
			p.emit(agents.Event{Kind: agents.EventMessage, Text: ev.Result})
		}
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
	} else if p.noShell != "" && !p.shellRan {
		// Claude Code calls this a success, but the agent ran none of its commands.
		p.failure = "no command could run in the sandbox: " + p.noShell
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

// loginMarkers are the lowercase fragments Claude Code reports when it is not
// signed in or its OAuth session expired or was revoked, for example
// "Invalid API key · Please run /login" and "OAuth token has expired".
var loginMarkers = []string{"/login", "not logged in", "invalid api key", "oauth token has expired", "oauth token revoked", "token has been revoked", "authentication_error", "authentication_failed"}

func resultQuota(result string, isError bool, apiError string) *agents.QuotaError {
	return resultQuotaAt(result, isError, apiError, time.Now())
}

// resultQuotaAt recognizes the usage-limit results Claude Code reports: the
// legacy "Claude AI usage limit reached|<unix>" sentinel, the
// "usage_limit_reached" API error, and the plain-text form "You've hit your
// 5-hour limit · resets 9:50pm (America/Montevideo)".
func resultQuotaAt(result string, isError bool, apiError string, now time.Time) *agents.QuotaError {
	message, reset, hasReset := strings.Cut(strings.TrimSpace(result), "|")
	explicit := hasReset && strings.EqualFold(message, "Claude AI usage limit reached")
	lower := strings.ToLower(result)
	limitText := strings.Contains(lower, "usage limit") || (strings.Contains(lower, "hit your") && strings.Contains(lower, "limit"))
	if !explicit && apiError != "usage_limit_reached" && (!isError || !limitText) {
		return nil
	}
	q := &agents.QuotaError{Message: process.Clip(result, 300)}
	if explicit {
		if seconds, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil && seconds > 0 {
			q.ResumeAt = time.Unix(seconds, 0)
		}
		return q
	}
	q.ResumeAt = textReset(result, now)
	return q
}

var resetText = regexp.MustCompile(`(?i)resets\s+(?:([a-z]{3})\s+(\d{1,2}),?\s+(?:at\s+)?)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*\(([^)]+)\)`)

// textReset reads "resets 9:50pm (Zone)" or "resets Dec 27, 9am (Zone)" and
// returns the next such moment after now, or the zero time when it cannot.
func textReset(result string, now time.Time) time.Time {
	m := resetText.FindStringSubmatch(result)
	if m == nil {
		return time.Time{}
	}
	loc, err := time.LoadLocation(strings.TrimSpace(m[6]))
	if err != nil {
		return time.Time{}
	}
	hour, _ := strconv.Atoi(m[3])
	minute := 0
	if m[4] != "" {
		minute, _ = strconv.Atoi(m[4])
	}
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}
	}
	hour %= 12
	if strings.EqualFold(m[5], "pm") {
		hour += 12
	}
	local := now.In(loc)
	if m[1] != "" {
		month, err := time.Parse("Jan", strings.ToUpper(m[1][:1])+strings.ToLower(m[1][1:]))
		day, derr := strconv.Atoi(m[2])
		if err != nil || derr != nil || day < 1 || day > 31 {
			return time.Time{}
		}
		at := time.Date(local.Year(), month.Month(), day, hour, minute, 0, 0, loc)
		// The text has no year: take the nearest date, which may have just passed.
		switch half := 183 * 24 * time.Hour; {
		case now.Sub(at) > half:
			at = at.AddDate(1, 0, 0)
		case at.Sub(now) > half:
			at = at.AddDate(-1, 0, 0)
		}
		return at
	}
	at := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at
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
