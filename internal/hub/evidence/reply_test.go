package evidence

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type replyStore struct {
	storage.Store
	provider string
	events   []tasks.Event
}

func (s replyStore) TaskSteps(context.Context, string) ([]storage.StepUsage, error) {
	return []storage.StepUsage{{Provider: s.provider, StepID: "write", StartedAt: time.Unix(1, 0)}}, nil
}

func (s replyStore) Events(context.Context, string, ...tasks.EventKind) ([]tasks.Event, error) {
	return s.events, nil
}

func TestRecoverReply(t *testing.T) {
	const claude = "[claude] result: success\n[status] exit status 0"
	const codex = "[codex] turn.completed\n[status] exit status 0"
	const paragraphs = "First paragraph.\n\nSecond paragraph."
	for _, tt := range []struct {
		name, provider, summary, message, want string
		reply                                  *string
	}{
		{name: "legacy Claude", provider: "claude", summary: "hello\n" + claude, want: "hello"},
		{name: "authored trailer", provider: "claude", summary: claude + "\n" + claude, want: claude},
		{name: "legacy Codex", provider: "codex", summary: "hello\n" + codex, want: "hello"},
		{name: "legacy empty", provider: "codex", summary: codex},
		{name: "legacy Antigravity warnings", provider: "antigravity", summary: "hello\n\nwarning\n", want: "hello"},
		{name: "legacy Antigravity paragraphs", provider: "antigravity", summary: paragraphs + "\n\nwarning\n", message: "earlier message\n" + paragraphs, want: paragraphs},
		{name: "legacy Antigravity clipped diagnostics", provider: "antigravity", summary: "…" + strings.Repeat("x", 4080) + "\n\nmore warnings"},
		{name: "legacy Antigravity ambiguous", provider: "antigravity", summary: paragraphs + "\n\nwarning\n"},
		{name: "lookalike from another adapter", provider: "fake", summary: claude, want: claude},
		{name: "recorded empty reply", provider: "claude", summary: claude, reply: new("")},
		{name: "recorded authored trailer", provider: "claude", summary: claude, reply: new(claude), want: claude},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			message, err := json.Marshal(map[string]string{"text": tt.message})
			if err != nil {
				t.Fatal(err)
			}
			h := History{Store: replyStore{provider: tt.provider, events: []tasks.Event{
				{Kind: tasks.AgentMessage, Seq: 1, Data: message},
			}}}
			step := workflows.StepEvidence{Step: "write", Output: tt.summary, Reply: tt.reply}
			event := tasks.Event{Kind: tasks.StepCompleted, Seq: 2, At: time.Unix(2, 0)}
			if err := h.RecoverReply(t.Context(), "t_0001", event, workflows.StepAgent, &step); err != nil {
				t.Fatal(err)
			}
			if got := step.Answer(); got != tt.want || step.Output != tt.summary {
				t.Fatalf("reply %q, audit output %q, want %q and %q", got, step.Output, tt.want, tt.summary)
			}
		})
	}
}

func TestRecoverCheckOutput(t *testing.T) {
	const status = "\n[status] exit status 0"
	for _, tt := range []struct {
		name, summary, message, want string
	}{
		{"stdout", "hello" + status, "", "hello"},
		{"stderr", "hello\n[stderr]\nwarning" + status, "", "hello"},
		{"stderr only", "[stderr]\nwarning" + status, "", ""},
		{"authored stderr label", "hello\n[stderr]\nquoted" + status, "hello\n[stderr]\nquoted", "hello\n[stderr]\nquoted"},
		{"authored exit status", "hello" + status + status, "", "hello" + status},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			message, err := json.Marshal(map[string]string{"text": tt.message})
			if err != nil {
				t.Fatal(err)
			}
			h := History{Store: replyStore{events: []tasks.Event{{Kind: tasks.AgentMessage, Seq: 1, Data: message}}}}
			step := workflows.StepEvidence{Step: "check", Output: tt.summary}
			if err := h.RecoverReply(t.Context(), "t_0001", tasks.Event{Kind: tasks.StepCompleted, Seq: 2}, workflows.StepCheck, &step); err != nil {
				t.Fatal(err)
			}
			if got := step.Answer(); got != tt.want || step.Output != tt.summary {
				t.Fatalf("stdout %q, audit output %q, want %q and %q", got, step.Output, tt.want, tt.summary)
			}
		})
	}
}
