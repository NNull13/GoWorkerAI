package hub

import (
	"context"
	"errors"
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
	var run modelRun
	if err := run.restore(t.Context(), db, tasks.Task{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	kept := workflows.Choice{Adapter: "claude", Model: "b"}
	models := []workflows.Choice{{Adapter: "codex", Model: "a"}, {Adapter: "codex", Model: "b"}, kept}
	if got, _ := run.remembered(stepProfile{0, "writer"}, models); got != kept {
		t.Errorf("writer = %+v, want %+v", got, kept)
	}
	if got, ok := run.remembered(stepProfile{0, "other"}, models); ok {
		t.Errorf("other profile = %+v, want none", got)
	}
	// A remembered model the profile no longer lists is never reused.
	if got, ok := run.remembered(stepProfile{0, "reviewer"}, models); ok {
		t.Errorf("unlisted model = %+v, want none", got)
	}
	if !run.refusedBefore[stepProfile{0, "writer"}] || run.refusedBefore[stepProfile{0, "reviewer"}] {
		t.Errorf("refusedBefore = %v", run.refusedBefore)
	}
}

func TestAdapterTurnsGoAroundAndPassOverWhatIsMissing(t *testing.T) {
	a, b, c := workflows.Choice{Adapter: "codex"}, workflows.Choice{Adapter: "claude"}, workflows.Choice{Adapter: "claude", Model: "opus"}
	all := []workflows.Choice{a, b, c}
	var turns adapterTurns
	// Before the daemon started, codex ran last and claude before it.
	before := func() ([]storage.ProviderModel, error) {
		return []storage.ProviderModel{{Provider: "claude"}, {Provider: "codex"}}, nil
	}
	for i, tt := range []struct {
		available []workflows.Choice
		want      workflows.Choice
	}{
		{all, c}, {all, b}, {all, a}, {all, c}, {[]workflows.Choice{a, c}, a}, {all, b}, {all, c}, {all, a},
	} {
		got, err := turns.next("writer", tt.available, before)
		if err != nil || got != tt.want {
			t.Fatalf("turn %d = %+v, %v, want %+v", i, got, err, tt.want)
		}
	}
	none := func() ([]storage.ProviderModel, error) { return nil, nil }
	if got, err := turns.next("reviewer", all, none); err != nil || got != a {
		t.Fatalf("first turn of another profile = %+v, %v", got, err)
	}
	failed := errors.New("store down")
	if _, err := turns.next("third", all, func() ([]storage.ProviderModel, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Fatalf("error = %v", err)
	}
}
