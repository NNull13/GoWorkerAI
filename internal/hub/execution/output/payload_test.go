package output

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestAgentMessageCoalescingAndPayloadLimit(t *testing.T) {
	step := Step{
		Attempt: &Attempt{Task: tasks.Task{AttemptID: "attempt"}},
		ID:      "implement", Index: 2,
	}
	step.observe(agents.Event{Kind: agents.EventMessage, Text: "hello"})
	step.observe(agents.Event{Kind: agents.EventMessage, Text: "world"})
	step.observe(agents.Event{Kind: agents.EventToolCall, Tool: "shell"})
	step.observe(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("é\x00", 3000)})
	if len(step.pending) != 3 || step.pending[0].payload.Text != "hello\nworld" {
		t.Fatalf("messages were not joined by line: %+v", step.pending)
	}
	last := step.pending[2]
	event := last.payload.event(last.kind, step.Index)
	if event.Kind != tasks.AgentMessage || event.Step != 2 || len(event.Data) > storage.MaxAgentEventBytes {
		t.Fatalf("record = %s at step %d, %d bytes", event.Kind, event.Step, len(event.Data))
	}
	var payload Payload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.StepID != "implement" || payload.AttemptID != "attempt" || !payload.Truncated ||
		!strings.HasPrefix(payload.Text, "é\x00") || strings.ContainsRune(payload.Text, '�') {
		t.Fatalf("bad truncation: %+v", payload)
	}
}

func TestAgentPayloadEventTerminatesOnOversizedMetadata(t *testing.T) {
	oversized := Payload{
		AttemptID: strings.Repeat("a", storage.MaxAgentEventBytes),
		StepID:    "step",
		Text:      "trimmed",
	}
	bounded := oversized.event(tasks.AgentMessage, 0)
	var clipped Payload
	if err := json.Unmarshal(bounded.Data, &clipped); err != nil {
		t.Fatal(err)
	}
	if clipped.Text != "" || !clipped.Truncated {
		t.Fatalf("expected observation text clipped to empty, got %+v", clipped)
	}
}
