package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func claimTestTask(t *testing.T, s *Store) tasks.Task {
	t.Helper()
	revision, err := s.Active(t.Context())
	if err != nil {
		revision = publishTestRevision(t, s, "{}")
	}
	submitTestTask(t, s, revision)
	task, err := s.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestPauseQuotaFreesSlotAndReadyQuotasWithSession(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	first := claimTestTask(t, s)
	// Another project: a task of the paused task's own project stays queued.
	second := submitProjectTask(t, s, tasks.Revision{ID: mustActive(t, s)}, "other")
	if err := s.PauseTask(ctx, first.ID, "stale", time.Now(), "", ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale attempt error = %v", err)
	}
	resume := time.Unix(1000, 0).UTC()
	if err := s.PauseTask(ctx, first.ID, first.AttemptID, resume, "sess-1", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	paused := assertStatus(t, s, first.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(resume) || paused.SessionID != "sess-1" || paused.AttemptID != "" || paused.Reason != tasks.PauseProviderLimit {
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
	if err := s.ReadyPaused(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadyPaused(ctx, first.ID); !errors.Is(err, storage.ErrConflict) {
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

func TestPausedTaskCancels(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	a := claimTestTask(t, s)
	if err := s.PauseTask(ctx, a.ID, a.AttemptID, time.Unix(1, 0), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, a.ID, tasks.Cancelled)
}

func TestRepinReadiesPausedTasks(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	quota := claimTestTask(t, s)
	if err := s.PauseTask(ctx, quota.ID, quota.AttemptID, time.Unix(1, 0), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	revision, err := s.Revision(ctx, quota.Revision)
	if err != nil {
		t.Fatal(err)
	}
	submitProjectTask(t, s, revision, "other")
	held, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, held.ID, held.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	// The store refuses a pause whose reason is unknown or whose resume time
	// does not match the reason.
	for _, bad := range []struct {
		resumeAt time.Time
		reason   string
	}{{time.Time{}, "weekly limit"}, {time.Unix(1, 0), tasks.PauseConfigChanged}, {time.Time{}, tasks.PauseRetryWindow}} {
		if err := s.PauseTask(ctx, held.ID, held.AttemptID, bad.resumeAt, "", bad.reason); err == nil {
			t.Fatalf("pause %q at %v succeeded", bad.reason, bad.resumeAt)
		}
	}
	if err := s.PauseTask(ctx, held.ID, held.AttemptID, time.Time{}, "fake:sess-1", tasks.PauseConfigChanged); err != nil {
		t.Fatal(err)
	}
	if due, err := s.DuePaused(ctx, time.Now()); err != nil || len(due) != 1 || due[0].ID != quota.ID {
		t.Fatalf("due paused = %v, %v; want only the limit pause", due, err)
	}
	next, err := s.Publish(ctx, held.Revision, []byte(`{"next":true}`), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Repin(ctx, "t_999", next.ID); err == nil {
		t.Fatal("repin of an unknown task succeeded")
	}
	if got, err := s.Repin(ctx, quota.ID, next.ID); err != nil || got.Status != tasks.Ready || !got.ResumeAt.IsZero() {
		t.Fatalf("repin of a limit pause = %+v, %v", got, err)
	}
	got, err := s.Repin(ctx, held.ID, next.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tasks.Ready || got.Revision != next.ID || got.Step != 1 || got.SessionID != "fake:sess-1" || got.Reason != "" || !got.ResumeAt.IsZero() {
		t.Fatalf("repinned task = %+v", got)
	}
	events, err := s.Events(ctx, held.ID, tasks.TaskRepinned)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), next.ID) {
		t.Fatalf("repin events = %+v, %v", events, err)
	}
	if _, err := s.Repin(ctx, held.ID, next.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("repin twice error = %v", err)
	}
}

// waitForPath claims a task and pauses it at its first step until a person
// chooses a path.
func waitForPath(t *testing.T, s *Store) tasks.Task {
	t.Helper()
	task := claimTestTask(t, s)
	if err := s.PauseDecision(t.Context(), task.ID, task.AttemptID, "fake:sess-1", json.RawMessage(`{"step":"route","missing":["classify.amount"]}`)); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestPickNeedsTheSamePause(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	choice := tasks.Event{Kind: tasks.StepDecided, Data: json.RawMessage(`{"step":"route","path":"big","by":"person"}`)}
	limited := claimTestTask(t, s)
	if err := s.PauseTask(ctx, limited.ID, limited.AttemptID, time.Unix(1, 0), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.ChoosePath(ctx, limited.ID, choice); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("a path for a task paused for a limit: %v, want a conflict", err)
	}
	if err := s.Cancel(ctx, limited.ID); err != nil {
		t.Fatal(err)
	}

	task := waitForPath(t, s)
	paused := assertStatus(t, s, task.ID, tasks.Paused)
	if paused.Reason != tasks.PauseDecisionNeeded || paused.SessionID != "fake:sess-1" || !paused.ResumeAt.IsZero() {
		t.Fatalf("paused task = %+v", paused)
	}
	events, err := s.Events(ctx, task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"decision":{"step":"route","missing":["classify.amount"]}`) {
		t.Fatalf("paused event = %+v, %v", events, err)
	}
	// Neither a timer nor a login answers for the person.
	if err := s.ReadyPaused(ctx, task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("ready without a path: %v, want a conflict", err)
	}
	other := choice
	other.Step = 1
	if err := s.ChoosePath(ctx, task.ID, other); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("a path for another step: %v, want a conflict", err)
	}
	if err := s.ChoosePath(ctx, task.ID, choice); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, task.ID, tasks.Ready); got.Step != 1 {
		t.Fatalf("task = %+v, want the step after the decision", got)
	}
	if err := s.ChoosePath(ctx, task.ID, choice); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("a second answer: %v, want a conflict", err)
	}
	if decided, err := s.Events(ctx, task.ID, tasks.StepDecided); err != nil || len(decided) != 1 {
		t.Fatalf("decisions = %+v, %v, want one", decided, err)
	}
	again, err := s.Claim(ctx)
	if err != nil || again.ID != task.ID || again.SessionID != "fake:sess-1" {
		t.Fatalf("claim = %+v, %v", again, err)
	}
}

func TestDecisionWaitFreesTheProject(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	waiting := waitForPath(t, s)
	// Only the project limits what runs, not the slots.
	if _, err := s.db.ExecContext(ctx, "UPDATE hub_state SET max_slots = 3"); err != nil {
		t.Fatal(err)
	}
	revision := tasks.Revision{ID: mustActive(t, s)}
	next := submitTestTask(t, s, revision)
	running, err := s.Claim(ctx)
	if err != nil || running.ID != next.ID {
		t.Fatalf("claim = %+v, %v, want the next task of the project", running, err)
	}
	if err := s.ChoosePath(ctx, waiting.ID, tasks.Event{Kind: tasks.StepDecided}); err != nil {
		t.Fatal(err)
	}
	// The project takes one task at a time, so the answered one waits its turn.
	if task, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim over the limit of the project = %+v, %v", task, err)
	}
	// Two unfinished tasks do not stop a publication: only one holds the project.
	if _, err := s.Publish(ctx, revision.ID, []byte(`{"v":2}`), storage.DispatchLimits{MaxSlots: 3, MaxParallel: map[string]int{running.Project: 1}}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	last := submitTestTask(t, s, tasks.Revision{ID: mustActive(t, s)})
	if err := s.Finish(ctx, running.ID, running.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.Claim(ctx)
	if err != nil || resumed.ID != waiting.ID {
		t.Fatalf("claim = %+v, %v, want the answered task before %s", resumed, err, last.ID)
	}
	// While it runs it holds its project again.
	if task, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim over the limit of the project = %+v, %v", task, err)
	}
}

func TestPauseQuotaHonorsCancellationRequest(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, time.Unix(1, 0), "s", tasks.PauseProviderLimit); err != nil {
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
	if err := s.RecordStepUsage(ctx, task.ID, "wrong", storage.StepUsage{Step: 0, StepID: "implement", Member: "agent", Profile: "agent", Provider: "fake", StartedAt: started}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("foreign attempt error = %v", err)
	}
	// Empty profile/provider is skipped without error.
	if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, storage.StepUsage{StartedAt: started}); err != nil {
		t.Fatalf("empty profile/provider error = %v", err)
	}
	known := storage.StepUsage{
		Step: 0, StepID: "implement", Member: "agent", Profile: "agent", Provider: "fake",
		StartedAt: started, Duration: 1500 * time.Millisecond,
		TokensIn: &zero, TokensOut: &zero, Cached: &zero, Reasoning: &zero, CostMicroUSD: &zero,
	}
	if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, known); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, time.Unix(1, 0), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadyPaused(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unknown := storage.StepUsage{Step: 0, StepID: "implement", Member: "agent", Profile: "agent", Provider: "fake", StartedAt: started.Add(time.Minute)}
	if err := s.RecordStepUsage(ctx, task.ID, second.AttemptID, unknown); err != nil {
		t.Fatal(err)
	}
	// Multiple step_usage rows for one attempt aggregate cleanly.
	if err := s.RecordStepUsage(ctx, task.ID, second.AttemptID, unknown); err != nil {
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

	// The work of a task appears once it ends, with the events that were asked for.
	if work, err := s.WorkSince(ctx, time.Time{}, tasks.EventKind(tasks.Queued)); err != nil || len(work) != 0 {
		t.Fatalf("work of an open task = %+v, %v", work, err)
	}
	if err := s.Finish(ctx, task.ID, second.AttemptID, tasks.Failed, "no", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	work, err := s.WorkSince(ctx, time.Time{}, tasks.EventKind(tasks.Queued))
	if err != nil || len(work) != 1 || work[0].ID != task.ID || work[0].EndedAt.IsZero() || len(work[0].Steps) != 3 || len(work[0].Events) == 0 {
		t.Fatalf("work = %+v, %v", work, err)
	}
	if later, err := s.WorkSince(ctx, work[0].EndedAt.Add(time.Millisecond)); err != nil || len(later) != 0 {
		t.Fatalf("later work = %+v, %v", later, err)
	}
}

func TestModelUsageFollowsEachRunAcrossModelsAndUTCDays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	s := &Store{db: db, readDB: db, now: time.Now}
	if err := s.createSchema(ctx); err != nil {
		t.Fatal(err)
	}
	task := claimTestTask(t, s)
	midnight := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	in, out, cached, reasoning, cost := int64(12), int64(8), int64(2), int64(1), int64(500)
	known := storage.StepUsage{
		Member: "ada", Profile: "team", Provider: "codex", Model: "first",
		StartedAt: midnight.Add(-time.Millisecond), Duration: 2 * time.Second,
		TokensIn: &in, TokensOut: &out, Cached: &cached, Reasoning: &reasoning, CostMicroUSD: &cost,
	}
	switched := known
	switched.Model, switched.StartedAt = "second", midnight
	other := switched
	other.Member, other.Cached = "bea", nil
	unknown := storage.StepUsage{Profile: "team", Provider: "codex", StartedAt: midnight, Duration: time.Second}
	defaultRun := known
	defaultRun.Model, defaultRun.StartedAt = "", midnight
	for _, run := range []storage.StepUsage{known, switched, other, unknown, defaultRun} {
		if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, run); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ModelUsageSince(ctx, midnight.Add(-time.Second))
	if err != nil || len(all) != 3 || all[0].Day != "2026-12-19" || all[0].Model != "first" {
		t.Fatalf("all model usage = %+v, %v", all, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ModelUsageSince(cancelled, midnight); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled usage read = %v", err)
	}
	day, err := s.ModelUsageSince(ctx, midnight)
	if err != nil || len(day) != 2 {
		t.Fatalf("model usage on the second day = %+v, %v", day, err)
	}
	first, second := day[0], day[1]
	if first.Day != "2026-12-20" || first.Provider != "codex" || first.Model != "" || first.Attempts != 2 ||
		first.UnknownAttempts != 1 || first.UnknownCostAttempts != 1 || first.UnknownOutputAttempts != 1 ||
		!slices.Equal(first.Members, []string{"ada"}) || first.DurationMS != 3000 {
		t.Errorf("default model = %+v", first)
	}
	if second.Model != "second" || !slices.Equal(second.Members, []string{"ada", "bea"}) || second.UnknownCacheAttempts != 1 {
		t.Errorf("second model = %+v", second)
	}
	// The legacy report groups by member and attempt. For the same step rows its
	// reported values add up to the same daily token, cost and duration totals.
	attempts, err := s.UsageSince(ctx, midnight)
	if err != nil || len(attempts) != 3 {
		t.Fatalf("attempt usage on the second day = %+v, %v", attempts, err)
	}
	var sums [6]int64
	for _, attempt := range attempts {
		for index, value := range []*int64{attempt.TokensIn, attempt.TokensOut, attempt.Cached, attempt.Reasoning, attempt.CostMicroUSD} {
			if value != nil {
				sums[index] += *value
			}
		}
		sums[5] += attempt.Duration.Milliseconds()
	}
	if got := [6]int64{first.TokensIn + second.TokensIn, first.TokensOut + second.TokensOut,
		first.Cached + second.Cached, first.Reasoning + second.Reasoning, first.CostMicroUSD + second.CostMicroUSD,
		first.DurationMS + second.DurationMS}; got != sums {
		t.Errorf("model sums = %v, attempt sums = %v", got, sums)
	}
}

func TestStepUsageAtomicWithAdvanceAndFinishAndSplitsByProfile(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	started := time.Unix(700, 0).UTC()
	in1, in2 := int64(10), int64(25)

	u1 := storage.StepUsage{
		Step: 0, StepID: "implement", Member: "writer", Profile: "writer", Provider: "fake",
		StartedAt: started, Duration: time.Second, TokensIn: &in1,
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}, u1); err != nil {
		t.Fatal(err)
	}
	u2 := storage.StepUsage{
		Step: 1, StepID: "review", Member: "reviewer", Profile: "reviewer", Provider: "fake",
		StartedAt: started.Add(time.Second), Duration: 2 * time.Second, TokensIn: &in2,
	}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}, u2); err != nil {
		t.Fatal(err)
	}

	// Verify exact step_usage rows persisted with step, step_id, and member.
	rows, err := s.readDB.QueryContext(ctx, `SELECT step, step_id, member, profile, provider, tokens_in FROM step_usage ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		step     int
		stepID   string
		member   string
		profile  string
		provider string
		tokensIn int64
	}
	var gotRows []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.step, &r.stepID, &r.member, &r.profile, &r.provider, &r.tokensIn); err != nil {
			t.Fatal(err)
		}
		gotRows = append(gotRows, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(gotRows) != 2 {
		t.Fatalf("step_usage rows = %+v, want 2", gotRows)
	}
	if gotRows[0] != (row{0, "implement", "writer", "writer", "fake", 10}) ||
		gotRows[1] != (row{1, "review", "reviewer", "reviewer", "fake", 25}) {
		t.Fatalf("step_usage rows = %+v", gotRows)
	}

	// UsageSince aggregates per (task, attempt, profile, provider), yielding two rows.
	agg, err := s.UsageSince(ctx, started)
	if err != nil || len(agg) != 2 {
		t.Fatalf("UsageSince = %+v, %v", agg, err)
	}
	if agg[0].Profile != "writer" || *agg[0].TokensIn != 10 || agg[1].Profile != "reviewer" || *agg[1].TokensIn != 25 {
		t.Fatalf("aggregated usage = %+v", agg)
	}
}

func TestAdvanceRollbackDropsStepUsageOnCancel(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	in := int64(42)
	u := storage.StepUsage{
		Step: 0, StepID: "implement", Member: "writer", Profile: "writer", Provider: "fake",
		StartedAt: time.Unix(800, 0).UTC(), Duration: time.Second, TokensIn: &in,
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}, u); !errors.Is(err, storage.ErrCancelRequested) {
		t.Fatalf("Advance error = %v, want ErrCancelRequested", err)
	}
	var count int
	if err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM step_usage`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rolled-back Advance persisted %d step_usage rows", count)
	}
}

func TestTaskStepsOrderAndNulls(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)

	// Empty task returns a non-nil empty slice.
	empty, err := s.TaskSteps(ctx, task.ID)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty TaskSteps = %#v, %v", empty, err)
	}
	if _, err := s.TaskSteps(ctx, "bad"); err == nil {
		t.Fatal("expected error for invalid task id")
	}

	in, outTokens, cost := int64(120), int64(45), int64(0)
	started := time.Unix(900, 0).UTC()
	u1 := storage.StepUsage{
		Step: 0, StepID: "write", Profile: "writer", Provider: "fake",
		StartedAt: started, Duration: 250 * time.Millisecond,
		TokensIn: &in, TokensOut: &outTokens, CostMicroUSD: &cost,
	}
	u2 := storage.StepUsage{
		Step: 1, StepID: "review", Profile: "reviewer", Provider: "fake",
		StartedAt: started.Add(time.Second), Duration: 100 * time.Millisecond,
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}, u1); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}, u2); err != nil {
		t.Fatal(err)
	}

	got, err := s.TaskSteps(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("TaskSteps = %+v, want 2", got)
	}
	if got[0].Step != 0 || got[0].StepID != "write" || got[0].Profile != "writer" || got[0].Duration != 250*time.Millisecond {
		t.Errorf("step 0 = %+v", got[0])
	}
	if got[0].TokensIn == nil || *got[0].TokensIn != 120 || got[0].TokensOut == nil || *got[0].TokensOut != 45 || got[0].CostMicroUSD == nil || *got[0].CostMicroUSD != 0 {
		t.Errorf("step 0 counts = in:%v out:%v cost:%v", got[0].TokensIn, got[0].TokensOut, got[0].CostMicroUSD)
	}
	if got[1].Step != 1 || got[1].StepID != "review" || got[1].Profile != "reviewer" || got[1].Duration != 100*time.Millisecond {
		t.Errorf("step 1 = %+v", got[1])
	}
	if got[1].TokensIn != nil || got[1].TokensOut != nil || got[1].CostMicroUSD != nil {
		t.Errorf("step 1 expected nil counts, got %+v", got[1])
	}
}

func TestActiveProviderQuotas(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	task := claimTestTask(t, s)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Millisecond)
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, deadline, "", tasks.PauseProviderLimit, storage.QuotaNotice{Provider: "codex", Reason: "provider_limit"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActiveProviderQuotas(ctx, deadline.Add(-time.Millisecond))
	if err != nil || len(got) != 1 || got[0].Provider != "codex" || got[0].Reason != "provider_limit" || !got[0].RenewsAt.Equal(deadline) || got[0].ExhaustedAt.IsZero() {
		t.Fatalf("projection = %+v, %v", got, err)
	}
	got, err = s.ActiveProviderQuotas(ctx, deadline)
	if err != nil || len(got) != 0 {
		t.Fatalf("expired projection = %+v, %v", got, err)
	}
	if err := s.ReadyPaused(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	got, err = s.ActiveProviderQuotas(ctx, deadline.Add(-time.Millisecond))
	if err != nil || len(got) != 0 {
		t.Fatalf("requeued projection = %+v, %v", got, err)
	}
}

func TestActiveProviderQuotasLegacy(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	task := claimTestTask(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	deadline := now.Add(time.Hour)
	if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, storage.StepUsage{Step: 0, Profile: "p", Provider: "claude", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, deadline, "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 1 || rows[0].Provider != "claude" || rows[0].Reason != "quota_limit" || !rows[0].RenewsAt.Equal(deadline) {
		t.Fatalf("legacy = %+v, %v", rows, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE step_usage SET step=1`); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 0 {
		t.Fatalf("mismatched usage = %+v, %v", rows, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM step_usage`); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 0 {
		t.Fatalf("missing usage = %+v, %v", rows, err)
	}
}

func TestActiveProviderQuotasReduction(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	first := claimTestTask(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	deadline := now.Add(time.Hour)
	pause := func(task tasks.Task, provider, reason string, until time.Time) {
		t.Helper()
		if err := s.PauseTask(ctx, task.ID, task.AttemptID, until, "", tasks.PauseProviderLimit, storage.QuotaNotice{Provider: provider, Reason: reason}); err != nil {
			t.Fatal(err)
		}
	}
	pause(first, "codex", "provider_limit", deadline)
	revision := tasks.Revision{ID: mustActive(t, s)}
	submitProjectTask(t, s, revision, "other")
	second, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pause(second, "codex", "retry_window", deadline)
	submitProjectTask(t, s, revision, "third")
	third, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pause(third, "claude", "provider_limit", deadline.Add(time.Hour))
	rows, err := s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 2 || rows[0].Provider != "codex" || rows[0].Reason != "retry_window" || rows[1].Provider != "claude" {
		t.Fatalf("tie and providers = %+v, %v", rows, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET resume_at = ? WHERE id = (SELECT task_id FROM attempts WHERE id = (SELECT MIN(id) FROM attempts))`, deadline.Add(2*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 2 || rows[0].Reason != "provider_limit" || !rows[0].RenewsAt.Equal(deadline.Add(2*time.Hour)) {
		t.Fatalf("latest deadline = %+v, %v", rows, err)
	}
}

func TestActiveProviderQuotasLegacyFix(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	task := claimTestTask(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, storage.StepUsage{Step: 1, Profile: "p", Provider: "fake", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO events(task_id, attempt_id, step, kind, data, created_at) SELECT task_id, id, 1, 'fix_attempt_started', '{}', ? FROM attempts WHERE closed_at IS NULL`, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, now.Add(time.Hour), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 1 || rows[0].Provider != "fake" {
		t.Fatalf("legacy fix = %+v, %v", rows, err)
	}
}

func TestActiveProviderQuotasReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	task := claimTestTask(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	deadline := now.Add(time.Hour)
	if err := s.PauseTask(t.Context(), task.ID, task.AttemptID, deadline, "session", tasks.PauseProviderLimit, storage.QuotaNotice{Provider: "codex", Reason: "provider_limit"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	got, err := s.Get(t.Context(), task.ID)
	if err != nil || got.Status != tasks.Paused || got.SessionID != "session" || !got.ResumeAt.Equal(deadline) {
		t.Fatalf("reopened task = %+v, %v", got, err)
	}
	rows, err := s.ActiveProviderQuotas(t.Context(), now)
	if err != nil || len(rows) != 1 || rows[0].Provider != "codex" || rows[0].Reason != "provider_limit" || !rows[0].RenewsAt.Equal(deadline) {
		t.Fatalf("reopened quota = %+v, %v", rows, err)
	}
}

func continuationUsage() storage.StepUsage {
	return storage.StepUsage{Step: 0, StepID: "implement", Profile: "dev", Provider: "fake", StartedAt: time.Now()}
}

func continuationRecord() storage.Continuation {
	return storage.Continuation{StepID: "implement", Profile: "dev", Provider: "fake", PreviousLog: "artifacts/t_0001/implement.log"}
}

func countRows(t *testing.T, s *Store, query string) int {
	t.Helper()
	var n int
	if err := s.readDB.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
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
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, time.Now().Add(-time.Second), "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadyPaused(ctx, task.ID); err != nil {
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

func TestModelTokensSinceUsesAdapterAndRollingWindow(t *testing.T) {
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	for _, row := range []storage.StepUsage{
		{Profile: "one", Provider: "fake", Model: "a", StartedAt: since, TokensIn: new(int64(5)), TokensOut: new(int64(2)), Cached: new(int64(1))},
		{Profile: "two", Provider: "fake", Model: "a", StartedAt: now, TokensOut: new(int64(3))},
		{Profile: "one", Provider: "fake", Model: "a", StartedAt: since.Add(-time.Millisecond), TokensIn: new(int64(100))},
		{Profile: "one", Provider: "codex", Model: "a", StartedAt: now, TokensIn: new(int64(100))},
		{Profile: "one", Provider: "fake", Model: "b", StartedAt: now},
		{Profile: "one", Provider: "fake", StartedAt: now, TokensIn: new(int64(100))},
	} {
		if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, row); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ModelTokensSince(ctx, "fake", since)
	if err != nil || len(got) != 2 || got["a"] != 10 || got["b"] != 0 {
		t.Fatalf("tokens = %v, %v", got, err)
	}
}

func TestProfileTurnsListTheOldestFirst(t *testing.T) {
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	for _, row := range []storage.StepUsage{
		{Profile: "one", Provider: "codex", StartedAt: now.Add(-3 * time.Hour)},
		{Profile: "one", Provider: "claude", StartedAt: now.Add(-2 * time.Hour)},
		{Profile: "one", Provider: "codex", StartedAt: now.Add(-time.Hour)},
		{Profile: "one", Provider: "claude", Model: "opus", StartedAt: now},
		{Profile: "one", Provider: "antigravity", StartedAt: since.Add(-time.Millisecond)},
		{Profile: "two", Provider: "fake", StartedAt: now},
	} {
		if err := s.RecordStepUsage(t.Context(), task.ID, task.AttemptID, row); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProfileTurns(t.Context(), "one", since)
	if want := []storage.ProviderModel{{Provider: "claude"}, {Provider: "codex"}, {Provider: "claude", Model: "opus"}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("turns = %+v, %v, want %+v", got, err, want)
	}
}

func TestActiveProviderQuotasModelAttribution(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	revision := tasks.Revision{}
	pause := func(task tasks.Task, until time.Time, notice storage.QuotaNotice) {
		t.Helper()
		if err := s.PauseTask(ctx, task.ID, task.AttemptID, until, "", tasks.PauseProviderLimit, notice); err != nil {
			t.Fatal(err)
		}
	}
	pause(claimTestTask(t, s), now.Add(time.Hour), storage.QuotaNotice{Provider: "claude", Model: "opus", Reason: "quota_limit"})
	revision.ID = mustActive(t, s)
	next := func(project string) tasks.Task {
		t.Helper()
		submitProjectTask(t, s, revision, project)
		task, err := s.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	pause(next("other"), now.Add(2*time.Hour), storage.QuotaNotice{Provider: "claude", Model: "sonnet", Reason: "provider_limit"})
	// Every configured model is exhausted: not attributable to a single model.
	pause(next("third"), now.Add(3*time.Hour), storage.QuotaNotice{Provider: "claude", Model: "opus", Reason: "quota_limit", Exhausted: []string{"opus", "sonnet"}})
	rows, err := s.ActiveProviderQuotas(ctx, now)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	if rows[0].Model != "opus" || !rows[0].RenewsAt.Equal(now.Add(time.Hour)) || rows[0].Reason != "quota_limit" ||
		rows[1].Model != "sonnet" || !rows[1].RenewsAt.Equal(now.Add(2*time.Hour)) || rows[1].Reason != "provider_limit" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestPauseQuotaWithoutResumeTimeWaitsForLogin(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, time.Time{}, "sess-1", tasks.PauseLoginRequired, storage.QuotaNotice{Provider: "claude", Reason: tasks.PauseLoginRequired}); err != nil {
		t.Fatal(err)
	}
	paused := assertStatus(t, s, task.ID, tasks.Paused)
	if !paused.ResumeAt.IsZero() || paused.Reason != tasks.PauseLoginRequired || paused.SessionID != "sess-1" {
		t.Fatalf("paused task = %+v", paused)
	}
	if due, err := s.DuePaused(ctx, time.Now().AddDate(100, 0, 0)); err != nil || len(due) != 0 {
		t.Fatalf("due = %+v, %v", due, err)
	}
	if rows, err := s.ActiveProviderQuotas(ctx, time.Now()); err != nil || len(rows) != 0 {
		t.Fatalf("a login pause is not a quota: %+v, %v", rows, err)
	}
	waiting, err := s.LoginPaused(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].ID != task.ID {
		t.Fatalf("login paused = %+v, %v", waiting, err)
	}
	if err := s.ReadyPaused(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, task.ID, tasks.Ready)
	if waiting, err = s.LoginPaused(ctx); err != nil || len(waiting) != 0 {
		t.Fatalf("login paused after ready = %+v, %v", waiting, err)
	}
}

func TestQuotaRecoveryGuardSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	openStore := func() *Store {
		t.Helper()
		conn, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		conn.SetMaxOpenConns(1)
		db := &Store{db: conn, readDB: conn, now: func() time.Time { return now }}
		if err := db.prepareSchema(ctx, path, migrations); err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := openStore()
	task := claimTestTask(t, db)
	deadline := now.Add(time.Hour)
	pause := func(reason string) {
		t.Helper()
		notice := storage.QuotaNotice{Provider: "codex", Exhausted: []string{"codex", "claude"}, Limits: []storage.ProviderQuota{
			{Provider: "codex", RenewsAt: deadline},
			{Provider: "claude", RenewsAt: deadline.Add(time.Hour)},
		}}
		if err := db.PauseTask(ctx, task.ID, task.AttemptID, deadline, "session", reason, notice); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	waits := func(guarded bool) []storage.QuotaWait {
		t.Helper()
		rows, err := db.QuotaWaits(ctx, now, task.ID)
		if err != nil || len(rows) != 1 || rows[0].Guarded != guarded || len(rows[0].Limits) != 2 {
			t.Fatalf("quota waits = %+v, %v", rows, err)
		}
		return rows
	}
	claim := func() {
		t.Helper()
		var err error
		task, err = db.Claim(ctx)
		if err != nil || task.SessionID != "session" {
			t.Fatalf("claim = %+v, %v", task, err)
		}
	}
	pause(tasks.PauseProviderLimit)
	first := waits(false)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.ReadyQuota(cancelled, "claude", now, first); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recovery = %v", err)
	}
	if ids, err := db.ReadyQuota(ctx, "claude", first[0].RefusedAt, first); err != nil || len(ids) != 0 {
		t.Fatalf("released from old reading = %v, %v", ids, err)
	}
	if ids, err := db.ReadyQuota(ctx, "claude", now, first); err != nil || !slices.Equal(ids, []string{task.ID}) {
		t.Fatalf("released from fresh reading = %v, %v", ids, err)
	}
	events, err := db.Events(ctx, task.ID, tasks.EventKind(tasks.Ready))
	if err != nil || len(events) != 1 {
		t.Fatalf("ready events = %+v, %v", events, err)
	}
	var event storage.QuotaRecovery
	if err := json.Unmarshal(events[0].Data, &event); err != nil || event.Reason != storage.QuotaRecovered ||
		event.Provider != "claude" || !event.ReadAt.Equal(now) || len(event.Limits) != 1 || event.Limits[0].Provider != "codex" {
		t.Fatalf("ready evidence = %+v, %v", event, err)
	}
	claim()
	pause(tasks.PauseRetryWindow)
	if ids, err := db.ReadyQuota(ctx, "claude", now, first); err != nil || len(ids) != 0 {
		t.Fatalf("released from stale pause = %v, %v", ids, err)
	}
	waits(true)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStore()
	if ids, err := db.ReadyQuota(ctx, "claude", now, waits(true)); err != nil || len(ids) != 0 {
		t.Fatalf("released guarded pause after reopen = %v, %v", ids, err)
	}
	now = deadline
	due, err := db.DuePaused(ctx, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %+v, %v", due, err)
	}
	if err := db.ReadyPaused(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	claim()
	deadline = now.Add(time.Hour)
	pause(tasks.PauseProviderLimit)
	waits(false)
}

func TestQuestionWaitsForItsAnswer(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	answer := json.RawMessage(`{"number":1,"step":"write","text":"Which order?","answer":"812"}`)
	task := claimTestTask(t, s)
	if err := s.AnswerQuestion(ctx, task.ID, 1, answer); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("an answer for a running task: %v, want a conflict", err)
	}
	if err := s.PauseQuestion(ctx, task.ID, task.AttemptID, "fake:sess-1", json.RawMessage(`{"number":1,"step":"write","text":"Which order?"}`)); err != nil {
		t.Fatal(err)
	}
	paused := assertStatus(t, s, task.ID, tasks.Paused)
	if paused.Reason != tasks.PauseAnswerNeeded || !paused.ResumeAt.IsZero() || paused.SessionID != "fake:sess-1" {
		t.Fatalf("paused task = %+v", paused)
	}
	// Neither a timer nor a login answers, and the project goes on meanwhile.
	if err := s.ReadyPaused(ctx, task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("ready without an answer: %v, want a conflict", err)
	}
	next := submitTestTask(t, s, tasks.Revision{ID: mustActive(t, s)})
	running, err := s.Claim(ctx)
	if err != nil || running.ID != next.ID {
		t.Fatalf("claim = %+v, %v, want the next task of the project", running, err)
	}
	if err := s.Finish(ctx, running.ID, running.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerQuestion(ctx, task.ID, 2, answer); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("an answer to another question: %v, want a conflict", err)
	}
	if err := s.AnswerQuestion(ctx, task.ID, 1, answer); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerQuestion(ctx, task.ID, 1, answer); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("a second answer: %v, want a conflict", err)
	}
	again, err := s.Claim(ctx)
	if err != nil || again.ID != task.ID || again.Step != task.Step || again.SessionID != "fake:sess-1" {
		t.Fatalf("claim = %+v, %v", again, err)
	}
}
