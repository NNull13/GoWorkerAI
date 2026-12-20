package sqlite

import (
	"errors"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func claimTestTask(t *testing.T, s *Store) tasks.Task {
	t.Helper()
	revision, err := s.Active(t.Context())
	if err != nil {
		revision = publishTestRevision(t, s, "none", "{}")
	}
	submitTestTask(t, s, revision)
	task, err := s.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestPauseQuotaFreesSlotAndRequeuesWithSession(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	first := claimTestTask(t, s)
	// Another project: a task of the paused task's own project stays queued.
	second := submitProjectTask(t, s, tasks.Revision{ID: mustActive(t, s)}, "other")
	if err := s.PauseQuota(ctx, first.ID, "stale", time.Now(), "", ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale attempt error = %v", err)
	}
	resume := time.Unix(1000, 0).UTC()
	if err := s.PauseQuota(ctx, first.ID, first.AttemptID, resume, "sess-1", "usage limit"); err != nil {
		t.Fatal(err)
	}
	paused := assertStatus(t, s, first.ID, tasks.PausedQuota)
	if !paused.ResumeAt.Equal(resume) || paused.SessionID != "sess-1" || paused.AttemptID != "" || paused.Reason != "usage limit" {
		t.Fatalf("paused task = %+v", paused)
	}
	// The slot is free: the second task claims while the first is paused.
	if got, err := s.Claim(ctx); err != nil || got.ID != second.ID {
		t.Fatalf("claim during pause = %+v, %v", got, err)
	}
	if due, err := s.DuePaused(ctx, resume.Add(-time.Millisecond)); err != nil || len(due) != 0 {
		t.Fatalf("early due = %+v, %v", due, err)
	}
	due, err := s.DuePaused(ctx, resume)
	if err != nil || len(due) != 1 || due[0].ID != first.ID {
		t.Fatalf("due = %+v, %v", due, err)
	}
	if err := s.Requeue(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, first.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second requeue error = %v", err)
	}
	if err := s.Finish(ctx, second.ID, mustAttempt(t, s, second.ID), tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.Claim(ctx)
	if err != nil || resumed.ID != first.ID || resumed.SessionID != "sess-1" {
		t.Fatalf("resumed claim = %+v, %v", resumed, err)
	}
	// The session is handed over once; the stored copy is gone.
	if again := assertStatus(t, s, first.ID, tasks.Running); again.SessionID != "" {
		t.Fatalf("session kept after claim: %+v", again)
	}
}

func mustActive(t *testing.T, s *Store) string {
	t.Helper()
	revision, err := s.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return revision.ID
}

func mustAttempt(t *testing.T, s *Store, id string) string {
	t.Helper()
	task, err := s.Get(t.Context(), id)
	if err != nil || task.AttemptID == "" {
		t.Fatalf("task = %+v, %v", task, err)
	}
	return task.AttemptID
}

func TestPausedTaskCancelsAndFails(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	a := claimTestTask(t, s)
	if err := s.PauseQuota(ctx, a.ID, a.AttemptID, time.Unix(1, 0), "", "limit"); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, a.ID, tasks.Cancelled)

	b := claimTestTask(t, s)
	if err := s.PauseQuota(ctx, b.ID, b.AttemptID, time.Unix(1, 0), "", "limit"); err != nil {
		t.Fatal(err)
	}
	if err := s.FailPaused(ctx, b.ID, "policy_changed"); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, b.ID, tasks.Failed); got.Reason != "policy_changed" {
		t.Fatalf("failed task = %+v", got)
	}
	if err := s.FailPaused(ctx, b.ID, "again"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("fail twice error = %v", err)
	}
}

func TestPauseQuotaHonorsCancellationRequest(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseQuota(ctx, task.ID, task.AttemptID, time.Unix(1, 0), "s", "limit"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, task.ID, tasks.Cancelled)
}

func TestUsageKeepsUnknownDistinctFromZero(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	started := time.Unix(500, 0).UTC()
	zero := int64(0)
	if err := s.RecordUsage(ctx, task.ID, "wrong", storage.AttemptUsage{Profile: "agent", Provider: "fake", StartedAt: started}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("foreign attempt error = %v", err)
	}
	// Empty profile/provider is skipped without error.
	if err := s.RecordUsage(ctx, task.ID, task.AttemptID, storage.AttemptUsage{StartedAt: started}); err != nil {
		t.Fatalf("empty profile/provider error = %v", err)
	}
	known := storage.AttemptUsage{
		Profile: "agent", Provider: "fake", StartedAt: started, Duration: 1500 * time.Millisecond,
		TokensIn: &zero, TokensOut: &zero, Cached: &zero, Reasoning: &zero, CostMicroUSD: &zero,
	}
	if err := s.RecordUsage(ctx, task.ID, task.AttemptID, known); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseQuota(ctx, task.ID, task.AttemptID, time.Unix(1, 0), "", "limit"); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unknown := storage.AttemptUsage{Profile: "agent", Provider: "fake", StartedAt: started.Add(time.Minute)}
	if err := s.RecordUsage(ctx, task.ID, second.AttemptID, unknown); err != nil {
		t.Fatal(err)
	}
	// Multiple step_usage rows for one attempt aggregate cleanly.
	if err := s.RecordUsage(ctx, task.ID, second.AttemptID, unknown); err != nil {
		t.Fatal(err)
	}
	got, err := s.UsageSince(ctx, started)
	if err != nil || len(got) != 2 {
		t.Fatalf("usage = %+v, %v", got, err)
	}
	if got[0].Attempt != 1 || got[1].Attempt != 2 || got[0].Duration != 1500*time.Millisecond {
		t.Fatalf("attempt numbering or duration wrong: %+v", got)
	}
	for _, p := range []*int64{got[0].TokensIn, got[0].TokensOut, got[0].Cached, got[0].Reasoning, got[0].CostMicroUSD} {
		if p == nil || *p != 0 {
			t.Fatalf("known zero lost: %+v", got[0])
		}
	}
	for _, p := range []*int64{got[1].TokensIn, got[1].TokensOut, got[1].Cached, got[1].Reasoning, got[1].CostMicroUSD} {
		if p != nil {
			t.Fatalf("unknown stored as a value: %+v", got[1])
		}
	}
	if later, err := s.UsageSince(ctx, started.Add(time.Second)); err != nil || len(later) != 1 {
		t.Fatalf("filtered usage = %+v, %v", later, err)
	}
}
