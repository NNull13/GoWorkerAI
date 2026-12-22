package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestScheduleRunsFakeWorkflowFromHubRun(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := New(Deps{
		Store: db, Specs: testAdapters(), Now: func() time.Time { return now },
		StateDir: t.TempDir(), Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}},
		NewAgent: fakeFactory,
	})
	if _, err := h.Publish(t.Context(), triggerConfig(minuteTrigger), "none", true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	startHub(t, h)
	deadline := time.Now().Add(5 * time.Second)
	var task tasks.Task
	for time.Now().Before(deadline) {
		items, err := db.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && items[0].Status == tasks.AwaitingApproval {
			task = items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if task.Source != "trigger/intake" {
		t.Fatalf("task at approval = %+v", task)
	}
	approval := soleApproval(t, db)
	if _, err := h.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, "smoke"); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.Succeeded)
}

type triggerCheckpointFailure struct {
	storage.Store
	err error
}

func (f triggerCheckpointFailure) SaveTrigger(ctx context.Context, state *storage.TriggerState, events ...storage.TriggerEvent) error {
	if state != nil && state.Pending == "" {
		return f.err
	}
	return f.Store.SaveTrigger(ctx, state, events...)
}

func TestScheduleRecoversAdmissionBeforeCursorCommit(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, minuteTrigger)
	failure := errors.New("checkpoint interrupted")
	h.db = triggerCheckpointFailure{db, failure}
	now = now.Add(time.Minute)
	if err := h.pollTriggers(ctx); !errors.Is(err, failure) {
		t.Fatalf("poll = %v, want injected failure after admission", err)
	}
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Pending != "2026-12-21T12:01:00Z" || state.Cursor != "2026-12-21T12:00:00Z" {
		t.Fatalf("crash state = %+v, %v", state, err)
	}

	h = newTriggerHub(t, db, &now, "")
	if err := h.pollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("recovered tasks = %+v, %v", items, err)
	}
	state, err = db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "" {
		t.Fatalf("recovered state = %+v, %v", state, err)
	}
}
