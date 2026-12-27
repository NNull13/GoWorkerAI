//go:build unix

package codex

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// parser reads the JSONL stream of codex exec --json. Only the
// thread/turn/item event schema is recognized; anything else is reported as
// message text and counted as unparsed.
type parser struct {
	lines     *process.Lines
	sink      func(agents.Event)
	events    int
	bad       int
	lost      bool // a line was discarded and no later message replaced it
	completed bool
	failure   string
	quota     *agents.QuotaError
	login     error
	message   string
	session   string
	usage     agents.Usage
	now       func() time.Time
}

type event struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	ThreadID string `json:"thread_id"`
	Item     *struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Text     string `json:"text"`
		Command  string `json:"command"`
		Server   string `json:"server"`
		Tool     string `json:"tool"`
		Output   string `json:"aggregated_output"`
		ExitCode *int   `json:"exit_code"`
		Path     string `json:"path"`
		Kind     string `json:"kind"`
	} `json:"item"`
	Usage *struct {
		Input     *int64 `json:"input_tokens"`
		Cached    *int64 `json:"cached_input_tokens"`
		Output    int64  `json:"output_tokens"`
		Reasoning int64  `json:"reasoning_output_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func newParser(sink func(agents.Event)) *parser {
	p := &parser{sink: sink, now: time.Now}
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
		p.lost = true
		return
	}
	var ev event
	ok, exact := agents.DecodeEvent(line, &ev)
	if !ok || ev.Type == "" {
		p.bad++
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
		return
	}
	p.events++
	if !exact {
		ev.Usage = nil // unknown is better than a wrong number
	}
	switch ev.Type {
	case "thread.started":
		if ev.ThreadID != "" {
			p.session = ev.ThreadID
			p.emit(agents.Event{Kind: agents.EventSession, SessionID: ev.ThreadID})
		}
	case "item.started":
		p.itemStarted(ev, line)
	case "item.completed":
		p.itemCompleted(ev, line)
	case "turn.started":
	case "turn.completed":
		p.completed, p.failure, p.quota, p.login = true, "", nil, nil
		p.usage = agents.Usage{}
		if ev.Usage != nil && ev.Usage.Input != nil && *ev.Usage.Input >= 0 {
			p.usage = agents.Usage{Known: true, TokensIn: *ev.Usage.Input,
				TokensOut: ev.Usage.Output, Reasoning: ev.Usage.Reasoning, CacheUnknown: true}
			if ev.Usage.Cached != nil && *ev.Usage.Cached >= 0 && *ev.Usage.Cached <= p.usage.TokensIn {
				p.usage.Cached, p.usage.CacheUnknown = *ev.Usage.Cached, false
			}
			p.emit(agents.Event{Kind: agents.EventUsage, Usage: p.usage})
		}
	case "turn.failed":
		p.completed, p.failure = false, "turn.failed"
		if ev.Error != nil && ev.Error.Message != "" {
			p.failure = ev.Error.Message
		}
		p.reportFailure()
	case "error":
		// A transient error such as "Reconnecting… 2/5" is followed by a
		// normal turn.completed, which clears the failure. An error with no
		// later turn.completed leaves the run failed.
		p.failure = "error event"
		if ev.Message != "" {
			p.failure = ev.Message
		}
		p.reportFailure()
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
	}
}

var quotaResetPattern = regexp.MustCompile(`(?i)try again at ([a-z]{3} \d{1,2})(?:st|nd|rd|th)(, \d{4} \d{1,2}:\d{2} [ap]m)\b`)

var sameDayResetPattern = regexp.MustCompile(`(?i)try again at (\d{1,2}:\d{2} [ap]m)\b`)

// loginMarkers are the lowercase fragments Codex reports when it is not
// signed in or its ChatGPT session expired or was revoked, for example
// "Your access token could not be refreshed because your refresh token was
// already used. Please log out and sign in again."
var loginMarkers = []string{"not logged in", "codex login", "sign in again", "signing in again", "log out and sign in", "token_expired", "token_revoked", "401 unauthorized"}

func (p *parser) reportFailure() {
	if p.quota == nil && agents.ContainsAny(p.failure, loginMarkers) {
		p.login = agents.LoginRequired(p.failure)
	}
	if strings.Contains(strings.ToLower(p.failure), "usage limit") {
		q := &agents.QuotaError{Message: process.Clip(p.failure, 300)}
		if m := quotaResetPattern.FindStringSubmatch(p.failure); m != nil {
			q.ResumeAt, _ = time.ParseInLocation("Jan 2, 2006 3:04 PM", strings.ToUpper(m[1]+m[2]), time.Local)
		} else if same := sameDayResetPattern.FindStringSubmatch(p.failure); same != nil {
			// Codex leaves the date out when the limit lifts on the day it is reported.
			if t, err := time.ParseInLocation("3:04 PM", strings.ToUpper(same[1]), time.Local); err == nil {
				today := p.now().In(time.Local)
				q.ResumeAt = time.Date(today.Year(), today.Month(), today.Day(), t.Hour(), t.Minute(), 0, 0, time.Local)
			}
		}
		// A follow-up error may omit the reset already reported for this turn.
		if p.quota == nil || !q.ResumeAt.IsZero() {
			p.quota = q
		}
	}
	p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
}

func (p *parser) itemStarted(ev event, line []byte) {
	switch {
	case ev.Item == nil:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
	case ev.Item.Type == "command_execution":
		p.emit(agents.Event{Kind: agents.EventToolCall, Tool: "command", CallID: ev.Item.ID,
			Text: process.Clip(ev.Item.Command, process.TailLimit)})
	case ev.Item.Type == "mcp_tool_call":
		p.emit(agents.Event{Kind: agents.EventToolCall, Tool: ev.Item.Server + "." + ev.Item.Tool, CallID: ev.Item.ID})
	case ev.Item.Type == "agent_message":
		// The completed item carries the text.
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
	}
}

func (p *parser) itemCompleted(ev event, line []byte) {
	if ev.Item == nil {
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
		return
	}
	switch ev.Item.Type {
	case "agent_message":
		p.message = ev.Item.Text
		p.lost = p.lost && strings.TrimSpace(ev.Item.Text) == ""
		p.emit(agents.Event{Kind: agents.EventMessage, Text: ev.Item.Text})
	case "command_execution":
		text := "exit unknown"
		if ev.Item.ExitCode != nil {
			text = fmt.Sprintf("exit %d", *ev.Item.ExitCode)
		}
		if out := ev.Item.Output; out != "" {
			text += "\n" + out
		}
		p.emit(agents.Event{Kind: agents.EventToolResult, Tool: "command", CallID: ev.Item.ID,
			Text: process.Clip(text, process.TailLimit)})
	case "mcp_tool_call":
		p.emit(agents.Event{Kind: agents.EventToolResult, Tool: ev.Item.Server + "." + ev.Item.Tool, CallID: ev.Item.ID})
	case "file_change":
		p.emit(agents.Event{Kind: agents.EventFileChange, Path: ev.Item.Path, Change: change(ev.Item.Kind)})
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: raw(line)})
	}
}

// change maps Codex's file change kinds to the normalized ones.
func change(kind string) string {
	switch kind {
	case "add", "create", "created":
		return "created"
	case "delete", "deleted":
		return "deleted"
	}
	return "modified"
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
