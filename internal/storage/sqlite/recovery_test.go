package sqlite

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestRecoveryRetryRollback(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	task := submitTestTask(t, s, revision)
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_reconciled BEFORE INSERT ON events WHEN NEW.kind = 'reconciled' BEGIN SELECT RAISE(ABORT, 'failed audit'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx, task.ID, "retry", nil); err == nil {
		t.Fatal("retry succeeded despite audit failure")
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("retry was not rolled back: %+v, %v", list, err)
	}
	if err := s.ResumeRecovery(ctx, false); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("resume after rollback: %v", err)
	}
}

func TestRecoveryRetryKeepsTheRequest(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	base := submitTestTask(t, s, revision)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "b", Commit: "c"}); err != nil {
		t.Fatal(err)
	}
	task, err := s.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "sandbox", Inputs: json.RawMessage(`{"a":1}`),
		Signature: testHash("based"), BaseTaskID: base.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	retry, err := s.Reconcile(ctx, task.ID, "retry", nil)
	if err != nil {
		t.Fatal(err)
	}
	if retry.BaseTaskID != base.ID || retry.ParentID != task.ID || retry.Source != "recovery" || retry.Status != tasks.Queued ||
		retry.Revision != task.Revision || retry.Workflow != task.Workflow || retry.Project != task.Project || string(retry.Inputs) != string(task.Inputs) {
		t.Fatalf("retry = %+v, original = %+v", retry, task)
	}
}

func TestPauseRecordsWhoAndWhy(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	task := submitTestTask(t, s, revision)

	if err := s.Pause(ctx, "operator", "freeze"); err != nil {
		t.Fatal(err)
	}
	if err := s.Pause(ctx, "operator", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim while paused = %v", err)
	}
	status, err := s.HubStatus(ctx)
	if err != nil || !status.Paused || status.PausedBy != "operator" || status.PausedWhy != "freeze" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := s.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if status, err := s.HubStatus(ctx); err != nil || status.Paused || status.PausedBy != "" || status.PausedWhy != "" {
		t.Fatalf("status after resume = %+v, %v", status, err)
	}

	claimed, err := s.Claim(ctx)
	if err != nil || claimed.ID != task.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	status, err = s.HubStatus(ctx)
	if err != nil || !status.Paused || status.PausedBy != "recovery" || status.PausedWhy != "task "+task.ID+" interrupted" {
		t.Fatalf("status after an interruption = %+v, %v", status, err)
	}
	events, err := s.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	var paused int
	for _, event := range events {
		if event.Kind == tasks.HubPaused {
			paused++
		}
	}
	if paused != 2 {
		t.Fatalf("hub_paused events = %d, want 2 (operator, recovery)", paused)
	}
}
