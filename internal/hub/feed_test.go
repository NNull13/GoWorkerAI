package hub

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestFeedBroadcastsToCurrentWaiters(t *testing.T) {
	var feed Feed
	feed.signal()
	first, second := feed.watch(""), feed.watch("")
	feed.signal()
	for _, waiter := range []<-chan struct{}{first, second} {
		select {
		case <-waiter:
		default:
			t.Fatal("waiter did not receive the signal")
		}
	}
	select {
	case <-feed.watch(""):
		t.Fatal("new waiter saw an earlier signal")
	default:
	}
}

func TestAgentMessageCoalescingAndPayloadLimit(t *testing.T) {
	step := stepOutput{
		attempt: &attemptOutput{task: tasks.Task{AttemptID: "attempt"}},
		id:      "implement", index: 2,
	}
	step.observe(agents.Event{Kind: agents.EventMessage, Text: "hello "})
	step.observe(agents.Event{Kind: agents.EventMessage, Text: "world"})
	step.observe(agents.Event{Kind: agents.EventToolCall, Tool: "shell"})
	step.observe(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("é\x00", 3000)})
	if len(step.pending) != 3 || step.pending[0].payload.Text != "hello world" {
		t.Fatalf("message chunks were not coalesced: %d records", len(step.pending))
	}
	last := step.pending[2]
	event := last.payload.event(last.kind, step.index)
	if event.Kind != tasks.AgentMessage || event.Step != 2 || len(event.Data) > storage.MaxAgentEventBytes {
		t.Fatalf("record = %s at step %d, %d bytes", event.Kind, event.Step, len(event.Data))
	}
	var payload agentPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.StepID != "implement" || payload.AttemptID != "attempt" || !payload.Truncated ||
		!strings.HasPrefix(payload.Text, "é\x00") || strings.ContainsRune(payload.Text, '�') {
		t.Fatalf("bad truncation: %+v", payload)
	}
}

func TestAgentPayloadEventTerminatesOnOversizedMetadata(t *testing.T) {
	oversized := agentPayload{
		AttemptID: strings.Repeat("a", storage.MaxAgentEventBytes),
		StepID:    "step",
		Text:      "trimmed",
	}
	bounded := oversized.event(tasks.AgentMessage, 0)
	var clipped agentPayload
	if err := json.Unmarshal(bounded.Data, &clipped); err != nil {
		t.Fatal(err)
	}
	if clipped.Text != "" || !clipped.Truncated {
		t.Fatalf("expected observation text clipped to empty, got %+v", clipped)
	}
}

func TestFeedSignalsOnlyMatchingTask(t *testing.T) {
	var feed Feed
	all, first, second := feed.watch(""), feed.watch("first"), feed.watch("second")
	feed.signalTasks([]string{"first"})
	select {
	case <-all:
	default:
		t.Fatal("global waiter not signaled")
	}
	select {
	case <-first:
	default:
		t.Fatal("matching waiter not signaled")
	}
	select {
	case <-second:
		t.Fatal("unrelated waiter signaled")
	default:
	}
}

// A window keeps a long read open all the time. It must not hold up a daemon
// that stops.
func TestEventsStopWaitingWhenTheHubStops(t *testing.T) {
	h := New(Deps{Store: openTestStore(t), StateDir: t.TempDir(), Specs: testAdapters()})
	done := make(chan error, 1)
	go func() {
		_, err := h.Events(t.Context(), 0, 10, time.Minute, "")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("events answered before the stop: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	h.stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("events kept waiting after the stop")
	}
}
