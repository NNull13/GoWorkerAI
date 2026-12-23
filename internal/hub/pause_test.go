package hub

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestPauseHoldsDispatchUntilResume(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	log := &stepLog{}
	h := revisionHub(t, db, t.TempDir(), log, nil)
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	log.hang.Store(true)
	running := submitOn(t, h, "plain", "repo")
	waitForStatus(t, db, running.ID, tasks.Running)

	if err := h.Pause(ctx, "  lunch break "); err != nil {
		t.Fatal(err)
	}
	if err := h.Pause(ctx, "ignored second reason"); err != nil {
		t.Fatalf("pausing a paused hub = %v", err)
	}
	queued := submitOn(t, h, "plain", "other")
	time.Sleep(100 * time.Millisecond) // several scheduler passes
	if got, err := db.Get(ctx, queued.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("task submitted while paused = %+v, %v; want queued", got, err)
	}
	if got, err := db.Get(ctx, running.ID); err != nil || got.Status != tasks.Running {
		t.Fatalf("running task = %+v, %v; the pause must not stop it", got, err)
	}
	status, err := h.Status(ctx)
	if err != nil || !status.Paused || status.PausedBy != "operator" || status.PausedWhy != "lunch break" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	events, err := db.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := countKind(events, tasks.HubPaused); n != 1 {
		t.Fatalf("hub_paused events = %d, want 1", n)
	}

	log.hang.Store(false)
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(ctx, running.ID); err != nil { // frees the only slot
		t.Fatal(err)
	}
	waitForStatus(t, db, queued.ID, tasks.Succeeded)
	if status, err := h.Status(ctx); err != nil || status.Paused || status.PausedBy != "" || status.PausedWhy != "" {
		t.Fatalf("status after resume = %+v, %v", status, err)
	}
}

func countKind(events []storage.FeedEvent, kind tasks.EventKind) int {
	n := 0
	for _, event := range events {
		if event.Kind == kind {
			n++
		}
	}
	return n
}

func TestPauseRejectsALongReason(t *testing.T) {
	h := New(Deps{Store: openTestStore(t)})
	err := h.Pause(t.Context(), strings.Repeat("x", MaxPauseReasonBytes+1))
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != InputInvalid {
		t.Fatalf("Pause = %v, want an invalid input error", err)
	}
	if status, err := h.Status(t.Context()); err != nil || status.Paused {
		t.Fatalf("status = %+v, %v; a rejected pause must not pause", status, err)
	}
}

func TestCancelTreeStopsTheMission(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	h := revisionHub(t, db, t.TempDir(), &stepLog{}, nil)
	publishConfig(t, h, twoProjectConfig)
	if err := h.Pause(ctx, ""); err != nil {
		t.Fatal(err)
	}
	submitChild := func(parent string) tasks.Task {
		t.Helper()
		key := fmt.Sprintf("%s/%d", parent, time.Now().UnixNano())
		task, _, err := h.Submit(ctx, storage.Request{Workflow: "plain", Project: "repo", Key: key, ParentTaskID: parent})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	root := submitChild("")
	done, live := submitChild(root.ID), submitChild(root.ID)
	grandchild := submitChild(live.ID)
	unrelated := submitChild("")
	if err := h.Cancel(ctx, done.ID); err != nil {
		t.Fatal(err)
	}

	cancelled, err := h.CancelTree(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{root.ID, live.ID, grandchild.ID}; !slices.Equal(cancelled, want) {
		t.Fatalf("cancelled = %v, want %v", cancelled, want)
	}
	for _, id := range []string{root.ID, done.ID, live.ID, grandchild.ID} {
		if got, err := db.Get(ctx, id); err != nil || got.Status != tasks.Cancelled {
			t.Fatalf("task %s = %+v, %v; want cancelled", id, got, err)
		}
	}
	if got, err := db.Get(ctx, unrelated.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("unrelated task = %+v, %v; want queued", got, err)
	}

	again, err := h.CancelTree(ctx, root.ID)
	if err != nil || len(again) != 0 {
		t.Fatalf("second CancelTree = %v, %v; want nothing left to cancel", again, err)
	}
	if _, err := h.CancelTree(ctx, "t_999"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("CancelTree of an unknown task = %v", err)
	}
}
