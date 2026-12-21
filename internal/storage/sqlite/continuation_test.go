package sqlite

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func continuationUsage() storage.StepUsage {
	return storage.StepUsage{Step: 0, StepID: "implement", Profile: "dev", Provider: "fake", StartedAt: time.Now()}
}

func continuationRecord() storage.Continuation {
	return storage.Continuation{StepID: "implement", Profile: "dev", Provider: "fake", PreviousLog: "artifacts/t_0001/implement.log"}
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.readDB.QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRecordContinuationCountsBudgetAcrossAttempts(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	for ordinal := 1; ordinal <= 2; ordinal++ {
		if err := s.RecordContinuation(ctx, task.ID, task.AttemptID, 0, 2, continuationRecord(), continuationUsage()); err != nil {
			t.Fatalf("continuation %d: %v", ordinal, err)
		}
	}
	// A quota pause closes the attempt; the next attempt shares the budget.
	if err := s.PauseQuota(ctx, task.ID, task.AttemptID, time.Now().Add(-time.Second), "", "limit"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadyQuota(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(ctx)
	if err != nil || next.AttemptID == task.AttemptID {
		t.Fatalf("claim = %+v, %v", next, err)
	}
	if err := s.RecordContinuation(ctx, next.ID, next.AttemptID, 0, 2, continuationRecord(), continuationUsage()); !errors.Is(err, storage.ErrContinueLimit) {
		t.Fatalf("exhausted budget error = %v", err)
	}
	// Another step has its own budget.
	if err := s.RecordContinuation(ctx, next.ID, next.AttemptID, 1, 2, continuationRecord(), continuationUsage()); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, task.ID, tasks.StepContinued)
	if err != nil || len(events) != 3 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	want := `{"step":"implement","profile":"dev","provider":"fake","ordinal":2,"fix_attempt":0,"previous_log":"artifacts/t_0001/implement.log"}`
	if string(events[1].Data) != want || events[1].Step != 0 {
		t.Fatalf("second event = %s step %d, want %s", events[1].Data, events[1].Step, want)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM step_usage`); got != 3 {
		t.Fatalf("usage rows = %d, want 3 (the rejected call writes none)", got)
	}
}

func TestRecordContinuationRejectsStaleAndCancellingAttempts(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	if err := s.RecordContinuation(ctx, task.ID, "stale", 0, 2, continuationRecord(), continuationUsage()); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale attempt error = %v", err)
	}
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordContinuation(ctx, task.ID, task.AttemptID, 0, 2, continuationRecord(), continuationUsage()); !errors.Is(err, storage.ErrCancelRequested) {
		t.Fatalf("cancelling error = %v", err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM step_usage`) + countRows(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'step_continued'`); n != 0 {
		t.Fatalf("rejected calls wrote %d rows", n)
	}
}

func TestRecordContinuationRollsBackUsageWhenEventFails(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	oversized := continuationRecord()
	oversized.PreviousLog = strings.Repeat("x", maxEventDataBytes)
	if err := s.RecordContinuation(ctx, task.ID, task.AttemptID, 0, 2, oversized, continuationUsage()); err == nil {
		t.Fatal("oversized event accepted")
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM step_usage`) + countRows(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'step_continued'`); n != 0 {
		t.Fatalf("failed transaction left %d rows", n)
	}
	if err := s.RecordContinuation(ctx, task.ID, task.AttemptID, 0, 2, continuationRecord(), continuationUsage()); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}
