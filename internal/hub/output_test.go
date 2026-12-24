package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestAgentFeedBoundsTenThousandEventsAndKeepsLastUsage(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	var runs int
	h := New(Deps{
		Store: db, Workspace: memoWorkspace{}, StateDir: t.TempDir(), Specs: testAdapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			runs++
			events := make([]agents.Event, 5000)
			events[0] = agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 1}}
			for i := 1; i < len(events)-1; i++ {
				events[i] = agents.Event{Kind: agents.EventError, Text: "retry"}
				if i%5 == 0 {
					events[i] = agents.Event{Kind: agents.EventToolCall, Tool: "test"}
				}
			}
			events[len(events)-1] = agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: int64(5000 * runs)}}
			return fake.New(fake.Config{Events: events, Usage: &agents.Usage{Known: true, TokensIn: int64(5000 * runs)}}), nil
		},
	})
	config := `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"first","type":"agent","profile":"agent"},
			{"id":"second","type":"agent","profile":"agent"}
		]}}
	}`
	if _, err := h.Publish(ctx, []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.run(ctx, attempt)
	events, err := db.Events(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var count, usages int
	for _, event := range events {
		if !strings.HasPrefix(string(event.Kind), "agent_") {
			continue
		}
		count++
		if len(event.Data) > storage.MaxAgentEventBytes {
			t.Fatalf("payload exceeds limit: %d bytes", len(event.Data))
		}
		if event.Kind == tasks.AgentUsage {
			usages++
			var payload struct {
				AttemptID    string `json:"attempt_id"`
				StepID       string `json:"step_id"`
				PromptBytes  *int   `json:"prompt_bytes"`
				FixAttempt   *int   `json:"fix_attempt"`
				Continuation *int   `json:"continuation"`
				Usage        struct {
					Known    bool  `json:"known"`
					TokensIn int64 `json:"tokens_in"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.AttemptID != attempt.AttemptID || event.Step != usages-1 ||
				payload.StepID != []string{"first", "second"}[usages-1] ||
				payload.PromptBytes == nil || payload.FixAttempt == nil || *payload.FixAttempt != 0 ||
				payload.Continuation == nil || *payload.Continuation != 0 ||
				!payload.Usage.Known || payload.Usage.TokensIn != int64(5000*usages) {
				t.Fatalf("last usage = %+v at step %d", payload, event.Step)
			}
		}
	}
	if runs != 2 || count != 652 || usages != 2 ||
		events[len(events)-1].Kind != tasks.EventKind(tasks.Succeeded) {
		t.Fatalf("runs = %d, observations = %d (usage = %d), tail = %+v", runs, count, usages, events[len(events)-2:])
	}
}

func TestAgentFeedStreamsBeforeCancelledStepReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := openTestStore(t)
	h := New(Deps{Store: db})
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	output := attemptOutput{hub: h, task: task}
	step := stepOutput{attempt: &output, id: "implement"}
	done := make(chan error, 1)
	go func() {
		_, err := step.run(ctx, fake.New(fake.Config{Hang: true}), agents.Step{Prompt: "live"})
		output.flushUsage(ctx)
		done <- err
	}()
	initial, err := db.Events(ctx, task.ID, tasks.EventKind(tasks.Running))
	if err != nil || len(initial) != 1 {
		t.Fatalf("running event = %+v, %v", initial, err)
	}
	live, err := h.Events(ctx, initial[0].Seq, 10, 2*time.Second, task.ID)
	if err != nil || len(live) != 1 || live[0].Kind != tasks.AgentMessage {
		t.Fatalf("live page = %+v, %v", live, err)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled fake returned success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled fake did not return")
	}
	tail, err := h.Events(t.Context(), live[0].Seq, 10, 0, task.ID)
	if err != nil || len(tail) != 1 || tail[0].Kind != tasks.AgentUsage {
		t.Fatalf("cancelled step did not preserve usage: %+v, %v", tail, err)
	}
}
