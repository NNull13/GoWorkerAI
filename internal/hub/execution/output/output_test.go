package output_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestAgentFeedBoundsTenThousandEventsAndKeepsLastUsage(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	var runs int
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.MemoWorkspace{}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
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
	h.Runner.Run(ctx, attempt)
	events, err := db.Events(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var count, usages, lost int
	for _, event := range events {
		if !strings.HasPrefix(string(event.Kind), "agent_") {
			continue
		}
		if event.Kind == tasks.AgentError {
			if payload := decode(t, event); payload.Reason == output.ReasonEventsLost {
				lost += payload.LostEvents
				continue
			}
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
	// The limit is no error of each batch: one notice after the end has all of it.
	last := events[len(events)-1]
	if runs != 2 || count != 652 || usages != 2 || lost != 2*4998-650 ||
		events[len(events)-2].Kind != tasks.EventKind(tasks.Succeeded) ||
		last.Kind != tasks.AgentError || decode(t, last).LostEvents != lost {
		t.Fatalf("runs = %d, observations = %d (usage = %d, lost = %d), tail = %+v", runs, count, usages, lost, events[len(events)-2:])
	}
}

func TestAgentFeedReportsObservationsDiscardedAtLimit(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	if _, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	task := hubtest.RunStored(t, db)
	attempt := output.Attempt{Recorder: &output.Recorder{Store: db}, Task: task}
	step := output.Step{Attempt: &attempt, ID: "implement"}
	agent := hubtest.AgentFunc(func(_ context.Context, _ agents.Step, sink func(agents.Event)) (agents.Result, error) {
		for range 501 {
			sink(agents.Event{Kind: agents.EventToolResult, Text: "result"})
		}
		return agents.Result{}, nil
	})
	if _, err := step.Run(ctx, agent, agents.Step{}); err != nil {
		t.Fatal(err)
	}
	attempt.ReportLoss(ctx, time.Nanosecond)
	results, err := db.Events(ctx, task.ID, tasks.AgentToolResult)
	if err != nil || len(results) != 500 {
		t.Fatalf("stored %d tool results, want 500: %v", len(results), err)
	}
	notices, err := db.Events(ctx, task.ID, tasks.AgentError)
	if err != nil || len(notices) != 1 {
		t.Fatalf("stored %d notices, want 1: %v", len(notices), err)
	}
	if payload := decode(t, notices[0]); payload.Reason != output.ReasonEventsLost || payload.LostEvents != 1 {
		t.Fatalf("notice = %+v, want one lost observation", payload)
	}
}

func TestAgentFeedStreamsBeforeCancelledStepReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db})
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt := output.Attempt{Recorder: h.Runner.Recorder, Task: task}
	step := output.Step{Attempt: &attempt, ID: "implement"}
	done := make(chan error, 1)
	go func() {
		_, err := step.Run(ctx, fake.New(fake.Config{Hang: true}), agents.Step{Prompt: "live"})
		attempt.FlushUsage(ctx)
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

func TestUsageEventSplitAndOrdinals(t *testing.T) {
	ctx := context.Background()
	db := hubtest.OpenStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt := output.Attempt{Recorder: hub.New(hub.Deps{Store: db}).Runner.Recorder, Task: task}
	for _, usage := range []agents.Usage{{Known: true, TokensIn: 9, Cached: 4}, {Known: true, TokensIn: 9, CacheUnknown: true}, {}} {
		attempt.Usage = &output.UsageObservation{StepID: "step", Usage: usage, PromptBytes: 42, FixAttempt: 2, Continuation: 1}
		attempt.FlushUsage(ctx)
	}
	events, err := db.Events(ctx, task.ID, tasks.AgentUsage)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	for i, event := range events {
		var data struct {
			PromptBytes  int            `json:"prompt_bytes"`
			FixAttempt   int            `json:"fix_attempt"`
			Continuation int            `json:"continuation"`
			Usage        map[string]any `json:"usage"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		fresh, ok := data.Usage["tokens_fresh"]
		if data.PromptBytes != 42 || data.FixAttempt != 2 || data.Continuation != 1 || ok != (i == 0) || (ok && fresh != float64(5)) {
			t.Fatalf("event %d: %+v", i, data)
		}
	}
}

// slowStore stores one batch at a time, as the only write connection of SQLite
// does, and takes writeTime for each one.
type slowStore struct {
	storage.Store
	connection chan struct{}
	writeTime  time.Duration
	stored     map[string][]tasks.Event // by task; the holder of connection writes it
}

func (s *slowStore) RecordAgentEvents(ctx context.Context, id, _ string, events []tasks.Event) error {
	select {
	case s.connection <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.connection }()
	select {
	case <-time.After(s.writeTime):
	case <-ctx.Done():
		return ctx.Err()
	}
	s.stored[id] = append(s.stored[id], events...)
	return nil
}

// The clock of the bubble is not real, so the speed of the machine does not matter.
func TestBusyStoreLosesNoEventsAndHoldsNoAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const calls, pace = 100, 100 * time.Millisecond
		store := &slowStore{connection: make(chan struct{}, 1), writeTime: 4 * time.Second, stored: map[string][]tasks.Event{}}
		var running sync.WaitGroup
		ids := []string{"t_0001", "t_0002", "t_0003"}
		for _, id := range ids {
			attempt := &output.Attempt{Recorder: &output.Recorder{Store: store}, Task: tasks.Task{ID: id, AttemptID: "at_0001"}}
			step := output.Step{Attempt: attempt, ID: "implement"}
			agent := hubtest.AgentFunc(func(_ context.Context, _ agents.Step, sink func(agents.Event)) (agents.Result, error) {
				started := time.Now()
				for i := range calls {
					sink(agents.Event{Kind: agents.EventToolCall, CallID: strconv.Itoa(i)})
					time.Sleep(pace)
				}
				if took := time.Since(started); took != calls*pace {
					t.Errorf("agent of %s took %s, want %s", id, took, calls*pace)
				}
				return agents.Result{}, nil
			})
			running.Go(func() {
				if _, err := step.Run(t.Context(), agent, agents.Step{}); err != nil {
					t.Error(err)
				}
			})
		}
		running.Wait()
		for _, id := range ids {
			if got := len(store.stored[id]); got != calls {
				t.Errorf("task %s has %d events, want %d", id, got, calls)
			}
			for i, event := range store.stored[id] {
				if payload := decode(t, event); payload.CallID != strconv.Itoa(i) {
					t.Fatalf("event %d of %s is call %s", i, id, payload.CallID)
				}
			}
		}
	})
}

// refusingStore refuses the next batches of what an agent reports.
type refusingStore struct {
	storage.Store
	refusals      int
	noticeRefused bool
	noticeWrites  int
}

func (s *refusingStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	if event.Kind == tasks.AgentError {
		s.noticeWrites++
		if s.noticeRefused && s.noticeWrites == 1 {
			return errors.New("notice write failed")
		}
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func (s *refusingStore) RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error {
	if s.refusals > 0 && strings.HasPrefix(string(events[0].Kind), "agent_") {
		s.refusals--
		return errors.New("disk is full")
	}
	return s.Store.RecordAgentEvents(ctx, id, attempt, events)
}

func TestTaskLogTellsLostEvents(t *testing.T) {
	for _, tt := range []struct {
		name     string
		refusals int
		want     []string // reasons of the events of the agent
		lost     string
	}{
		{"none lost", 0, []string{"no_changes", "no_changes", "incomplete"}, ""},
		{"told before the next event", 2, []string{"events_lost", "incomplete"}, ": 2"},
		{"told after the attempt", 3, []string{"events_lost"}, ": 3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			if _, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
				t.Fatal(err)
			}
			task := hubtest.RunStored(t, db)
			attempt := output.Attempt{Recorder: &output.Recorder{Store: &refusingStore{Store: db, refusals: tt.refusals}}, Task: task}
			attempt.RecordReason(ctx, "implement", 0, output.ReasonNoChanges)
			attempt.RecordReason(ctx, "implement", 0, output.ReasonNoChanges)
			attempt.RecordReason(ctx, "implement", 0, output.ReasonIncomplete)
			if err := db.Finish(ctx, task.ID, task.AttemptID, tasks.Failed, "failed", tasks.Delivery{}); err != nil {
				t.Fatal(err)
			}
			attempt.ReportLoss(ctx, time.Nanosecond)
			attempt.ReportLoss(ctx, time.Nanosecond)
			events, err := db.Events(ctx, task.ID, tasks.AgentError)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, event := range events {
				payload := decode(t, event)
				got = append(got, payload.Reason)
				if payload.Reason == output.ReasonEventsLost &&
					(!strings.HasSuffix(payload.Text, tt.lost) || payload.StepID != "implement" || payload.AttemptID != task.AttemptID) {
					t.Errorf("notice = %+v, want the count %q", payload, tt.lost)
				}
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Errorf("reasons = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEndedTaskRetriesLossNotice(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	store := &refusingStore{Store: db, refusals: math.MaxInt, noticeRefused: true}
	h := hub.New(hub.Deps{
		Store: store, Workspace: hubtest.MemoWorkspace{}, StateDir: t.TempDir(),
		Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory,
	})
	h.RetryEvery = time.Nanosecond
	hubtest.PublishConfig(t, h, `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"only","type":"agent","profile":"agent"}]}}
	}`)
	hubtest.SubmitOn(t, h, "demo", "repo")
	attempt, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.Runner.Run(ctx, attempt)
	task, err := db.Get(ctx, attempt.ID)
	if err != nil || task.Status != tasks.Succeeded {
		t.Fatalf("task = %+v, %v, want succeeded", task, err)
	}
	if store.noticeWrites != 2 {
		t.Fatalf("notice write attempts = %d, want 2", store.noticeWrites)
	}
	events, err := db.Events(ctx, task.ID, tasks.AgentError)
	if err != nil || len(events) != 1 {
		t.Fatalf("agent errors = %+v, %v, want one notice", events, err)
	}
	if payload := decode(t, events[0]); payload.Reason != output.ReasonEventsLost || payload.StepID != "only" || payload.LostEvents == 0 {
		t.Fatalf("notice = %+v", payload)
	}
	outcome, err := db.Events(ctx, task.ID, tasks.EventKind(tasks.Succeeded))
	if err != nil || len(outcome) != 1 || outcome[0].Seq >= events[0].Seq {
		t.Fatalf("outcome = %+v, %v, want outcome before notice %d", outcome, err, events[0].Seq)
	}
}

func decode(t *testing.T, event tasks.Event) output.Payload {
	t.Helper()
	var payload output.Payload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}
