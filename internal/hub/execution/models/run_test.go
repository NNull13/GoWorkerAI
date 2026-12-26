package models

import (
	"context"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type eventStore struct {
	storage.Store
	events []tasks.Event
}

func (s eventStore) Events(context.Context, string, ...tasks.EventKind) ([]tasks.Event, error) {
	return s.events, nil
}

func TestModelRunKeysRememberedModelByStepAndProfile(t *testing.T) {
	db := eventStore{events: []tasks.Event{
		{Kind: tasks.ModelSelected, Step: 0, Data: []byte(`{"profile":"writer","provider":"codex","model":"a"}`)},
		{Kind: tasks.ModelFallback, Step: 0, Data: []byte(`{"profile":"writer","from":"a","to_provider":"claude","to":"b"}`)},
		{Kind: tasks.ModelSelected, Step: 0, Data: []byte(`{"profile":"reviewer","provider":"codex","model":"x"}`)},
	}}
	var run Run
	if err := run.Restore(t.Context(), db, tasks.Task{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	kept := workflows.Choice{Adapter: "claude", Model: "b"}
	listed := []workflows.Choice{{Adapter: "codex", Model: "a"}, {Adapter: "codex", Model: "b"}, kept}
	if got, _ := run.remembered(stepProfile{0, "writer"}, listed); got != kept {
		t.Errorf("writer = %+v, want %+v", got, kept)
	}
	if got, ok := run.remembered(stepProfile{0, "other"}, listed); ok {
		t.Errorf("other profile = %+v, want none", got)
	}
	// A remembered model the profile no longer lists is never reused.
	if got, ok := run.remembered(stepProfile{0, "reviewer"}, listed); ok {
		t.Errorf("unlisted model = %+v, want none", got)
	}
	if !run.refusedBefore[stepProfile{0, "writer"}] || run.refusedBefore[stepProfile{0, "reviewer"}] {
		t.Errorf("refusedBefore = %v", run.refusedBefore)
	}
}
