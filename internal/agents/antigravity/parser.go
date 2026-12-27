package antigravity

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

type parser struct {
	lines                                *process.Lines
	sink                                 func(agents.Event)
	workspace, session, message, failure string
	providerError                        string
	emptyAfterDenied                     string
	usage                                agents.Usage
	result                               bool
	lost                                 bool // a line was discarded and no later response replaced it
	calls                                map[int]bool
	texts                                map[int]string
}

// streamEvent is one NDJSON line of agy 1.6.1 stream-json output. Init lines
// carry the conversation id at the top level; step and result payloads are
// nested under a key named after their event.
type streamEvent struct {
	Event        string     `json:"event"`
	Conversation string     `json:"conversation_id"`
	Step         stepUpdate `json:"step_update"`
	Result       struct {
		Status   string          `json:"status"`
		Response string          `json:"response"`
		Error    json.RawMessage `json:"error"`
		Denied   []deniedAction  `json:"denied_actions"`
		Usage    *tokenUsage     `json:"usage"`
	} `json:"result"`
}

type stepUpdate struct {
	Index     int    `json:"step_index"`
	StepType  string `json:"step_type"`
	State     string `json:"state"`
	TextDelta string `json:"text_delta"`
	Tool      string `json:"tool_name"`
	ToolInfo  struct {
		Parameters map[string]any  `json:"parameters"`
		Output     string          `json:"output"`
		Error      json.RawMessage `json:"error"`
	} `json:"tool_info"`
}

type deniedAction struct {
	Action  string `json:"action"`
	Display string `json:"display_name"`
}

type tokenUsage struct {
	In       int64 `json:"input_tokens"`
	Out      int64 `json:"output_tokens"`
	Thinking int64 `json:"thinking_tokens"`
	Cached   int64 `json:"cache_read_tokens"`
}

func newParser(ws string, sink func(agents.Event)) *parser {
	p := &parser{workspace: ws, sink: sink, calls: map[int]bool{}, texts: map[int]string{}}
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
		p.lost = true
		return
	}
	if line := strings.TrimSpace(string(b)); strings.HasPrefix(line, "AGY_ERROR:") {
		p.providerError = line
		p.emit(agents.Event{Kind: agents.EventError, Text: process.Clip(line, process.TailLimit)})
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
		p.step(e.Step)
	case "result":
		p.finish(e)
	default:
		p.emit(agents.Event{Kind: agents.EventMessage, Text: process.Clip(string(b), process.TailLimit)})
	}
}

func (p *parser) step(u stepUpdate) {
	switch u.StepType {
	case "agent_response":
		// Text arrives as deltas; the message is complete when the step is done.
		p.texts[u.Index] += u.TextDelta
		if u.State == "DONE" {
			if text := strings.TrimSpace(p.texts[u.Index]); text != "" {
				p.message = text
				p.emit(agents.Event{Kind: agents.EventMessage, Text: text})
			}
			delete(p.texts, u.Index)
		}
	case "error_message":
		p.emit(agents.Event{Kind: agents.EventError, Text: cmpText(jsonText(u.ToolInfo.Error), u.TextDelta)})
	case "tool":
		id := strconv.Itoa(u.Index)
		if !p.calls[u.Index] {
			p.calls[u.Index] = true
			raw, _ := json.Marshal(u.ToolInfo.Parameters)
			p.emit(agents.Event{Kind: agents.EventToolCall, Tool: u.Tool, CallID: id, Text: string(raw)})
		}
		if u.State != "DONE" && u.State != "ERROR" {
			return
		}
		failed := jsonText(u.ToolInfo.Error)
		p.emit(agents.Event{Kind: agents.EventToolResult, Tool: u.Tool, CallID: id, Text: cmpText(failed, u.ToolInfo.Output)})
		if u.State == "DONE" && failed == "" && isWrite(u.Tool) {
			if path, ok := u.ToolInfo.Parameters["Path"].(string); ok && inside(path, p.workspace) {
				rel, _ := filepath.Rel(p.workspace, path)
				p.emit(agents.Event{Kind: agents.EventFileChange, Path: rel, Change: "modified"})
			}
		}
	}
}

func isWrite(tool string) bool {
	return strings.Contains(tool, "write") || strings.Contains(tool, "edit") || strings.Contains(tool, "replace")
}

func isRead(tool string) bool {
	switch strings.ToLower(tool) {
	case "read_file", "list_dir", "list_directory", "glob", "grep", "grep_search", "find_by_name", "search_file_content":
		return true
	}
	return false
}

func (p *parser) finish(e streamEvent) {
	r := e.Result
	p.result = true
	previous := p.message
	if r.Response != "" {
		p.message = r.Response
		p.lost = p.lost && strings.TrimSpace(r.Response) == ""
	}
	if r.Status == "ERROR" {
		p.failure = cmpText(jsonText(r.Error), "result reported an error")
		p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
	}
	var blocked, deniedReads []string
	for _, d := range r.Denied {
		name := cmpText(d.Action, d.Display)
		if isRead(d.Action) {
			deniedReads = append(deniedReads, name)
			p.emit(agents.Event{Kind: agents.EventMessage, Text: "Warning: policy denied read: " + name})
		} else {
			blocked = append(blocked, name)
		}
	}
	if len(blocked) > 0 {
		p.failure = "policy blocked actions: " + strings.Join(blocked, ", ")
		p.emit(agents.Event{Kind: agents.EventError, Text: p.failure})
	}
	if r.Status == "SUCCESS" && len(deniedReads) > 0 && strings.TrimSpace(r.Response) == "" {
		p.emptyAfterDenied = strings.Join(deniedReads, ", ")
		p.message = ""
	}
	// The hub uses the last message event as the report, so warnings must precede it.
	if strings.TrimSpace(p.message) != "" && (len(deniedReads) > 0 || p.message != previous) {
		p.emit(agents.Event{Kind: agents.EventMessage, Text: p.message})
	}
	if u := r.Usage; u != nil {
		p.usage = agents.Usage{Known: true, TokensIn: u.In, TokensOut: u.Out, Cached: u.Cached, Reasoning: u.Thinking}
		p.emit(agents.Event{Kind: agents.EventUsage, Usage: p.usage})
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
	var o struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &o) == nil && o.Message != "" {
		return o.Message
	}
	if string(b) == "null" {
		return ""
	}
	return string(b)
}

var resetPattern = regexp.MustCompile(`(?i)resets in[ \t]+(\d+[hms](?:[ \t]*\d+[hms])*)\b`)

func (p *parser) quotaError(stderr string, now time.Time) *agents.QuotaError {
	return quota(p.providerError+"\n"+p.failure+"\n"+stderr, now)
}

// loginMarkers are the lowercase fragments agy reports when it is not signed
// in or its session expired, for example "not logged in, run agy login" and
// the API status UNAUTHENTICATED.
var loginMarkers = []string{"not logged in", "agy login", "unauthenticated", "session expired", "please log in", "please sign in"}

// loginError reports a missing or expired agy login found in text.
func loginError(text string) error {
	if !agents.ContainsAny(text, loginMarkers) {
		return nil
	}
	return agents.LoginRequired(strings.TrimSpace(text))
}

func quota(text string, now time.Time) *agents.QuotaError {
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "resource_exhausted") && !strings.Contains(lower, "429") && !strings.Contains(lower, "quota reached") && !strings.Contains(lower, "usage limit reached") {
		return nil
	}
	q := &agents.QuotaError{Message: process.Clip(strings.TrimSpace(text), 300)}
	if m := resetPattern.FindStringSubmatch(lower); m != nil {
		if delay, err := time.ParseDuration(strings.Join(strings.Fields(m[1]), "")); err == nil {
			q.ResumeAt = now.Add(delay)
		}
	}
	return q
}
