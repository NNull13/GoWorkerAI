package sqlite

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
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
	status, err = s.HubStatus(ctx)
	if err != nil || status.Paused || status.PausedBy != "" || status.PausedWhy != "" {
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

// TestResumeRecoveryKeepsHeldProjects checks that resuming refuses only an
// interruption that holds every project and never releases a held project.
func TestResumeRecoveryKeepsHeldProjects(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// interrupt leaves task, the oldest one of project a, interrupted.
		interrupt  func(t *testing.T, s *Store, task tasks.Task)
		force      bool
		wantErr    error
		wantPaused bool
	}{
		{name: "project hold under an operator pause", interrupt: func(t *testing.T, s *Store, task tasks.Task) {
			interruptNext(t, s, task.ID, storage.HoldProject)
			if err := s.Pause(t.Context(), "operator", "lunch"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unverified process", interrupt: func(t *testing.T, s *Store, task tasks.Task) {
			interruptNext(t, s, task.ID, storage.HoldAll)
		}, wantErr: storage.ErrConflict, wantPaused: true},
		{name: "unexpected stop", interrupt: func(t *testing.T, s *Store, task tasks.Task) {
			claimID(t, s, task.ID)
			if err := s.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, wantErr: storage.ErrConflict, wantPaused: true},
		{name: "forced over an unexpected stop", interrupt: func(t *testing.T, s *Store, task tasks.Task) {
			claimID(t, s, task.ID)
			if err := s.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, submitted := heldStore(t, ":memory:", "a", "a", "b")
			tt.interrupt(t, s, submitted[0])
			if err := s.ResumeRecovery(t.Context(), tt.force); !errors.Is(err, tt.wantErr) {
				t.Fatalf("resume = %v, want %v", err, tt.wantErr)
			}
			assertHeld(t, s, "a", submitted[0].ID)
			if tt.wantPaused {
				if _, err := s.Claim(t.Context()); !errors.Is(err, storage.ErrPaused) {
					t.Fatalf("claim after a refused resume = %v", err)
				}
				return
			}
			claimID(t, s, submitted[2].ID)
			if task, err := s.Claim(t.Context()); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("claim in a held project after resume = %+v, %v", task, err)
			}
		})
	}
}

func TestResumeOrphans(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	rev, err := s.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(project string) tasks.Task {
		t.Helper()
		if _, err := s.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: project, Signature: testHash(project)}); err != nil {
			t.Fatal(err)
		}
		task, err := s.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	cancelled := claim("cancelled")
	if err := s.Cancel(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	task := claim("cut")
	const limit = 2
	cut := func(want tasks.Status) {
		t.Helper()
		if err := s.ResumeOrphans(ctx, limit); err != nil {
			t.Fatal(err)
		}
		assertStatus(t, s, task.ID, want)
		if want != tasks.Ready {
			return
		}
		again, err := s.Claim(ctx)
		if err != nil || again.ID != task.ID || again.Step != task.Step || again.AttemptID == task.AttemptID {
			t.Fatalf("claim after a cut = %+v, %v, want the same step in a new attempt", again, err)
		}
		task = again
	}
	cut(tasks.Ready)
	assertStatus(t, s, cancelled.ID, tasks.Cancelled)
	cut(tasks.Ready)
	// Progress starts the count again.
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	task.Step++
	cut(tasks.Ready)
	cut(tasks.Ready)
	// So does a step that the task goes past without running it.
	if err := s.PassSteps(ctx, task.ID, task.AttemptID, []tasks.Event{{Kind: tasks.StepDecided, Step: task.Step}}); err != nil {
		t.Fatal(err)
	}
	task.Step++
	cut(tasks.Ready)
	cut(tasks.Ready)
	// A stop in order is not a sign of a step that kills the daemon.
	if err := s.Requeue(ctx, task.ID, task.AttemptID); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, task.ID, task.AttemptID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second requeue of an attempt = %v, want a conflict", err)
	}
	if task, err = s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	cut(tasks.Interrupted)
	// Only its project waits for a person.
	if other := claim("other"); other.Project != "other" {
		t.Fatalf("claimed %+v, want a task of another project", other)
	}
}
