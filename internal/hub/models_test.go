package hub

import (
	"context"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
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
		{Kind: tasks.ModelSelected, Step: 0, Data: []byte(`{"profile":"writer","model":"a"}`)},
		{Kind: tasks.ModelFallback, Step: 0, Data: []byte(`{"profile":"writer","from":"a","to":"b"}`)},
		{Kind: tasks.ModelSelected, Step: 0, Data: []byte(`{"profile":"reviewer","model":"x"}`)},
	}}
	var run modelRun
	if err := run.restore(t.Context(), db, tasks.Task{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	models := []string{"a", "b"}
	if got := run.remembered(stepProfile{0, "writer"}, models); got != "b" {
		t.Errorf("writer = %q, want b", got)
	}
	if got := run.remembered(stepProfile{0, "other"}, models); got != "" {
		t.Errorf("other profile = %q, want none", got)
	}
	// A remembered model the profile no longer lists is never reused.
	if got := run.remembered(stepProfile{0, "reviewer"}, models); got != "" {
		t.Errorf("unlisted model = %q, want none", got)
	}
	if !run.refusedBefore[stepProfile{0, "writer"}] || run.refusedBefore[stepProfile{0, "reviewer"}] {
		t.Errorf("refusedBefore = %v", run.refusedBefore)
	}
}
