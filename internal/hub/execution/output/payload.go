package output

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

type agentObservation struct {
	kind    tasks.EventKind
	payload Payload
}

// Payload is the data of an agent event.
type Payload struct {
	AttemptID    string         `json:"attempt_id"`
	StepID       string         `json:"step_id"`
	Text         string         `json:"text,omitempty"`
	Tool         string         `json:"tool,omitempty"`
	CallID       string         `json:"call_id,omitempty"`
	Path         string         `json:"path,omitempty"`
	Change       string         `json:"change,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	Usage        map[string]any `json:"usage,omitempty"`
	Truncated    bool           `json:"truncated,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	LostEvents   int            `json:"lost_events,omitempty"`
	PromptBytes  *int           `json:"prompt_bytes,omitempty"`
	FixAttempt   *int           `json:"fix_attempt,omitempty"`
	Continuation *int           `json:"continuation,omitempty"`
}

func eventBytes(event agents.Event) int {
	return len(event.Text) + len(event.Tool) + len(event.CallID) +
		len(event.Path) + len(event.Change) + len(event.SessionID)
}

// event encodes a copy of p, so clipping an oversized payload leaves p intact.
func (p *Payload) event(kind tasks.EventKind, step int) tasks.Event {
	bounded := *p
	data, _ := json.Marshal(bounded)
	// Escaping can expand strings. Keep the metadata and trim the observation
	// fields until the encoded payload itself fits.
	for limit := storage.MaxAgentEventBytes / 2; len(data) > storage.MaxAgentEventBytes; limit /= 2 {
		bounded.clip(limit)
		data, _ = json.Marshal(bounded)
		if limit == 0 {
			break
		}
	}
	return tasks.Event{Kind: kind, Step: step, Data: data}
}

func (p *Payload) clip(limit int) {
	for _, field := range []*string{&p.Text, &p.Tool, &p.CallID, &p.Path, &p.Change, &p.SessionID} {
		if len(*field) > limit {
			*field = clipAgentField(*field, limit)
			p.Truncated = true
		}
	}
}

func (p *Payload) clipText(limit int) string {
	if len(p.Text) > limit {
		p.Truncated = true
		return clipAgentField(p.Text, limit)
	}
	return p.Text
}

func clipAgentField(text string, limit int) string {
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return strings.Clone(text[:limit])
}

func agentEventKind(kind agents.EventKind) tasks.EventKind {
	switch kind {
	case agents.EventMessage:
		return tasks.AgentMessage
	case agents.EventToolCall:
		return tasks.AgentToolCall
	case agents.EventToolResult:
		return tasks.AgentToolResult
	case agents.EventFileChange:
		return tasks.AgentFileChange
	case agents.EventUsage:
		return tasks.AgentUsage
	case agents.EventError:
		return tasks.AgentError
	case agents.EventSession:
		return tasks.AgentSession
	default:
		return ""
	}
}
