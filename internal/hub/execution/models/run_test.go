package models

import (
	"context"
	"encoding/json"
	"testing"
	"time"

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

func TestModelRunDiscardsOnlyRecoveredProviderLimits(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	codex := storage.ProviderQuota{Provider: "codex", RenewsAt: now.Add(time.Hour)}
	claude := storage.ProviderQuota{Provider: "claude", RenewsAt: now.Add(time.Hour)}
	move, err := json.Marshal(map[string]any{"quotas": []storage.ProviderQuota{codex}})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := json.Marshal(storage.QuotaRecovery{Reason: storage.QuotaRecovered, Provider: "codex", Limits: []storage.ProviderQuota{claude}})
	if err != nil {
		t.Fatal(err)
	}
	db := eventStore{events: []tasks.Event{
		{Kind: tasks.TaskRepinned, Data: move},
		{Kind: tasks.EventKind(tasks.Ready), Data: ready},
	}}
	var run Run
	if err := run.Restore(t.Context(), db, tasks.Task{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if limit := run.SavedLimit(workflows.Profile{Adapter: "codex"}, now); !limit.End.IsZero() {
		t.Fatalf("recovered provider still closed: %+v", limit)
	}
	if limit := run.SavedLimit(workflows.Profile{Adapter: "claude"}, now); !limit.End.Equal(claude.RenewsAt) {
		t.Fatalf("alternate limit = %+v, want %v", limit, claude.RenewsAt)
	}
}

func TestModelRunKeepsTheLimitsThatPausedTheTask(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	paused := func(data string) tasks.Event {
		return tasks.Event{Kind: tasks.EventKind(tasks.Paused), Data: []byte(data)}
	}
	ready := func(data string) tasks.Event {
		return tasks.Event{Kind: tasks.EventKind(tasks.Ready), Data: []byte(data)}
	}
	limit := paused(`{"reason":"provider_limit","quota_reason":"provider_limit","provider":"codex","model":"a","resume_at":"2026-12-26T13:00:00.0009Z"}`)
	profile := workflows.Profile{Adapter: "codex", Model: "a"}
	for _, tt := range []struct {
		name   string
		events []tasks.Event
		want   time.Time
	}{
		{"one limit", []tasks.Event{limit, ready(`{"reason":"quota_elapsed"}`)}, now.Add(time.Hour)},
		{"every model", []tasks.Event{paused(`{"reason":"provider_limit","provider":"codex","resume_at":"2026-12-26T13:00:00Z","exhausted":["a","b"],
			"limits":[{"Provider":"codex","Model":"a","RenewsAt":"2026-12-26T14:00:00Z"},{"Provider":"codex","Model":"b","RenewsAt":"2026-12-26T13:00:00Z"}]}`)}, now.Add(2 * time.Hour)},
		{"over", []tasks.Event{paused(`{"reason":"retry_window","provider":"codex","model":"a","resume_at":"2026-12-26T11:59:00Z"}`)}, time.Time{}},
		{"the provider had room early", []tasks.Event{limit, ready(`{"reason":"quota_recovered","provider":"codex"}`)}, time.Time{}},
		{"another configuration", []tasks.Event{limit, {Kind: tasks.TaskRepinned, Data: []byte(`{"from":"a","to":"b"}`)}}, time.Time{}},
		{"a budget is no limit", []tasks.Event{paused(`{"reason":"budget","resume_at":"2026-12-26T13:00:00Z"}`)}, time.Time{}},
		{"a login is no limit", []tasks.Event{paused(`{"reason":"login_required","provider":"codex","quota_reason":"login_required"}`)}, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var run Run
			if err := run.Restore(t.Context(), eventStore{events: tt.events}, tasks.Task{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			if got := run.SavedLimit(profile, now).End; !got.Equal(tt.want) {
				t.Fatalf("closed until %v, want %v", got, tt.want)
			}
		})
	}
}
