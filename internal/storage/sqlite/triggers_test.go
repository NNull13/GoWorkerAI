package sqlite

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestGitHubTriggerPublicationCursors(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"github/owner/repo/ready", "pull_request/owner/repo/main"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
			s.SetClock(func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) })
			if _, err := s.Publish(ctx, "none", []byte(`{}`), storage.DispatchLimits{MaxSlots: 1,
				Triggers: map[string]string{"intake": source}}); err != nil {
				t.Fatal(err)
			}
			state, err := s.TriggerState(ctx, "intake")
			if err != nil || state.Cursor != "2026-12-21T12:00:00.000Z" {
				t.Fatalf("cursor = %q, %v, want exact minute boundary", state.Cursor, err)
			}
		})
	}
}

func TestSyncTriggersKeepsUnchangedStateAndTreatsNilAsEmpty(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	expected, version := "none", 0
	publish := func(triggers map[string]string) {
		t.Helper()
		version++
		revision, err := s.Publish(ctx, expected, fmt.Appendf(nil, `{"v":%d}`, version),
			storage.DispatchLimits{MaxSlots: 1, Triggers: triggers})
		if err != nil {
			t.Fatal(err)
		}
		expected = revision.ID
	}
	const nightly = "schedule/UTC/0 9 * * *"
	publish(map[string]string{"a": nightly, "b": "fire"})
	if err := s.SetTriggerPaused(ctx, "a", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTrigger(ctx, &storage.TriggerState{ID: "a", Cursor: "2026-12-21T09:00:00Z",
		Pending: "2026-12-22T09:00:00Z", Deferred: "max_open"}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Hour)
	publish(map[string]string{"a": nightly})
	state, err := s.TriggerState(ctx, "a")
	if err != nil || !state.Paused || state.Cursor != "2026-12-21T09:00:00Z" ||
		state.Pending != "2026-12-22T09:00:00Z" || state.Deferred != "max_open" {
		t.Fatalf("unchanged trigger state = %+v, %v", state, err)
	}
	if _, err := s.TriggerState(ctx, "b"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("removed trigger b = %v, want not found", err)
	}

	publish(nil)
	if _, err := s.TriggerState(ctx, "a"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("nil triggers kept a: %v", err)
	}
	publish(map[string]string{"a": nightly})
	state, err = s.TriggerState(ctx, "a")
	if err != nil || state.Paused || state.Cursor != "2026-12-21T13:00:00Z" || state.Pending != "" {
		t.Fatalf("re-added trigger state = %+v, %v", state, err)
	}
}

func TestSetTriggerPausedAuditsChangesOnly(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	if _, err := s.Publish(ctx, "none", []byte(`{}`), storage.DispatchLimits{MaxSlots: 1,
		Triggers: map[string]string{"a": "fire"}}); err != nil {
		t.Fatal(err)
	}
	for _, paused := range []bool{true, true, false, false} {
		if err := s.SetTriggerPaused(ctx, "a", paused); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetTriggerPaused(ctx, "missing", true); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing trigger = %v", err)
	}
	events, err := s.TriggerEvents(ctx, "a", 10)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.TriggerResumed || events[1].Kind != tasks.TriggerPaused {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
}
