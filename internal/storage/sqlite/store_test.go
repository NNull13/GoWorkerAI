package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestPublishAndSubmitAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run store?#.sqlite")
	left := openTestStore(t, path)
	right := openTestStore(t, path)
	initial := publishTestRevision(t, left, "none", "initial")
	request := storage.Request{Workflow: "demo", Project: "sandbox", Key: "one", Signature: "original"}
	first, err := left.Submit(ctx, initial.ID, request)
	if err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 2)
	for i, s := range []*Store{left, right} {
		go func() {
			snapshots := []string{"left", "right"}
			_, err := s.Publish(ctx, initial.ID, []byte(snapshots[i]))
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a != nil && !errors.Is(a, storage.ErrConflict) || b != nil && !errors.Is(b, storage.ErrConflict) || (a == nil) == (b == nil) {
		t.Fatalf("publish results = %v, %v", a, b)
	}
	current, err := left.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old, err := right.Revision(ctx, initial.ID)
	if err != nil || string(old.Data) != "initial" {
		t.Fatalf("original revision = %+v, %v", old, err)
	}
	duplicate, err := right.Submit(ctx, "unused", request)
	if err != nil || duplicate.ID != first.ID || duplicate.Revision != initial.ID || !duplicate.Deduplicated {
		t.Fatalf("duplicate = %+v, %v", duplicate, err)
	}
	request.Signature = "changed"
	if _, err := left.Submit(ctx, current.ID, request); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("changed request error = %v", err)
	}
	request.Key = ""
	if _, err := left.Submit(ctx, initial.ID, request); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale revision error = %v", err)
	}

	const concurrent = 20
	var group sync.WaitGroup
	group.Add(concurrent)
	for i := range concurrent {
		go func() {
			defer group.Done()
			stores := []*Store{left, right}
			if _, err := stores[i%2].Submit(ctx, current.ID, request); err != nil {
				t.Errorf("submit: %v", err)
			}
		}()
	}
	group.Wait()
	listed, err := right.List(ctx)
	if err != nil || len(listed) != concurrent+1 {
		t.Fatalf("list returned %d tasks, %v", len(listed), err)
	}
	for i, task := range listed {
		if task.Seq != int64(i+1) {
			t.Fatalf("task %d has sequence %d", i, task.Seq)
		}
		claimed, err := left.Claim(ctx)
		if err != nil || claimed.ID != task.ID || claimed.AttemptID == "" {
			t.Fatalf("claim = %+v, %v, want %s", claimed, err, task.ID)
		}
		if _, err := right.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("second claim error = %v", err)
		}
		if err := right.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoveryAndApprovalTransitions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	revision := publishTestRevision(t, s, "none", "initial")
	first := submitTestTask(t, s, revision)
	second := submitTestTask(t, s, revision)
	running, err := s.Claim(ctx)
	if err != nil || running.ID != first.ID {
		t.Fatalf("claim = %+v, %v", running, err)
	}
	if err := s.Advance(ctx, first.ID, running.AttemptID, json.RawMessage(`{"artifact":"one"}`)); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := s.PauseApproval(ctx, first.ID, running.AttemptID, storage.Gate{Hash: "test-hash", Subject: json.RawMessage(`{"review":1}`), Expires: expires}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim while waiting = %v", err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending approvals = %+v, %v", pending, err)
	}
	approval := pending[0]
	if approval.TaskID != first.ID || approval.AttemptID != running.AttemptID || approval.Step != 1 ||
		!approval.Expires.Equal(expires) || string(approval.Subject) != `{"review":1}` {
		t.Fatalf("unexpected approval %+v", approval)
	}
	if _, err := s.Decide(ctx, approval.ID, "wrong-hash", tasks.Approve, ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("wrong hash decision = %v", err)
	}
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Decision("unknown"), ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("invalid decision error = %v", err)
	}
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Reject, ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second decision = %v", err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	approved, err := s.Claim(ctx)
	if err != nil || approved.ID != first.ID || approved.Step != 2 || approved.AttemptID == running.AttemptID {
		t.Fatalf("post-approval claim = %+v, %v", approved, err)
	}
	if err := s.Advance(ctx, first.ID, running.AttemptID, json.RawMessage(`{}`)); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale advance = %v", err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after recovery = %v", err)
	}
	assertStatus(t, s, first.ID, tasks.Interrupted)
	assertStatus(t, s, second.ID, tasks.Queued)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after reopening paused store = %v", err)
	}
	if err := s.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(ctx)
	if err != nil || next.ID != second.ID {
		t.Fatalf("claim after resume = %+v, %v", next, err)
	}
	events, err := s.Events(ctx, first.ID)
	if err != nil || len(events) != 7 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if events[2].Kind != "step_completed" || events[2].Step != 0 || string(events[2].Data) != `{"artifact":"one"}` {
		t.Fatalf("unexpected step event %+v", events[2])
	}
}

func TestCancelExpireAndSupersede(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "initial")
	cancelled := submitTestTask(t, s, revision)
	if err := s.Cancel(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, cancelled.ID, tasks.Cancelled)
	cancelled = submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil || task.ID != cancelled.ID {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, json.RawMessage(`{}`)); !errors.Is(err, storage.ErrCancelRequested) {
		t.Fatalf("advance while cancelling = %v", err)
	}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, cancelled.ID, tasks.Cancelled)

	waiting := submitTestTask(t, s, revision)
	task, err = s.Claim(ctx)
	if err != nil || task.ID != waiting.ID {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	now := time.Now()
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: "old", Subject: json.RawMessage(`{}`), Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if err := s.Supersede(ctx, pending[0].ID, "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, "old", tasks.Approve, ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("superseded decision = %v", err)
	}
	task, err = s.Claim(ctx)
	if err != nil || task.ID != waiting.ID || task.Step != 0 {
		t.Fatalf("claim superseded gate = %+v, %v", task, err)
	}
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: "new", Subject: json.RawMessage(`{}`), Expires: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, now); err != nil {
		t.Fatal(err)
	}
	task = assertStatus(t, s, waiting.ID, tasks.Failed)
	if task.Reason != "approval_expired" {
		t.Fatalf("expiration reason = %q", task.Reason)
	}
	queued := submitTestTask(t, s, revision)
	task, err = s.Claim(ctx)
	if err != nil || task.ID != queued.ID {
		t.Fatalf("claim after expiry = %+v, %v", task, err)
	}
}

func TestInterruptedTransitionRollsBackWithoutAudit(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "initial")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_interruption BEFORE INSERT ON events
		WHEN NEW.kind = 'interrupted' BEGIN SELECT RAISE(ABORT, 'audit write failed'); END`); err != nil {
		t.Fatal(err)
	}
	delivery := tasks.Delivery{Branch: "goworker/" + task.ID, Commit: "abc123"}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Interrupted, "cleanup_failed", delivery); err == nil {
		t.Fatal("interruption committed despite the failed audit write")
	}
	current := assertStatus(t, s, task.ID, tasks.Running)
	if current.Delivery != nil {
		t.Fatalf("delivery survived rollback: %+v", current.Delivery)
	}
	if current.AttemptID != task.AttemptID {
		t.Fatalf("attempt changed to %q after rollback", current.AttemptID)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim after rollback = %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_interruption"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Interrupted, "cleanup_failed", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, task.ID, tasks.Interrupted)
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after interruption = %v", err)
	}
}

func TestDeliveryPersistsAcrossMigrationAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, schema+`
		PRAGMA user_version = 1;
		INSERT INTO revisions (id, data, created_at) VALUES ('old', CAST('{}' AS BLOB), 0);
		UPDATE hub SET revision = 'old';
		INSERT INTO tasks (revision, workflow, project, inputs, signature, status)
		VALUES ('old', 'demo', 'sandbox', CAST('{}' AS BLOB), '', 'succeeded');
	`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTestStore(t, path)
	revision, err := s.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	submitTestTask(t, s, revision)
	delivered, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := tasks.Delivery{Branch: "goworker/" + delivered.ID, Commit: "0123456789abcdef"}
	if err := s.Finish(ctx, delivered.ID, delivered.AttemptID, tasks.Succeeded, "", want); err != nil {
		t.Fatal(err)
	}
	submitTestTask(t, s, revision)
	empty, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, empty.ID, empty.AttemptID, tasks.Succeeded, "no changes to deliver", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	listed, err := s.List(ctx)
	if err != nil || len(listed) != 3 {
		t.Fatalf("reopened tasks = %+v, %v", listed, err)
	}
	if listed[0].ID != "t_0001" || listed[0].Status != tasks.Succeeded || listed[0].Delivery != nil {
		t.Errorf("migrated task = %+v", listed[0])
	}
	if task := listed[1]; task.ID != delivered.ID || task.Status != tasks.Succeeded || task.Delivery == nil || *task.Delivery != want {
		t.Errorf("delivered task = %+v, delivery = %+v", task, task.Delivery)
	}
	if task := listed[2]; task.ID != empty.ID || task.Status != tasks.Succeeded || task.Delivery != nil || task.Reason != "no changes to deliver" {
		t.Errorf("unchanged task = %+v", task)
	}
}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func publishTestRevision(t *testing.T, s *Store, expected, data string) tasks.Revision {
	t.Helper()
	revision, err := s.Publish(context.Background(), expected, []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func submitTestTask(t *testing.T, s *Store, revision tasks.Revision) tasks.Task {
	t.Helper()
	return submitProjectTask(t, s, revision, "sandbox")
}

func submitProjectTask(t *testing.T, s *Store, revision tasks.Revision, project string) tasks.Task {
	t.Helper()
	task, err := s.Submit(context.Background(), revision.ID, storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func assertStatus(t *testing.T, s *Store, id string, status tasks.Status) tasks.Task {
	t.Helper()
	task, err := s.Get(context.Background(), id)
	if err != nil || task.Status != status {
		t.Fatalf("task = %+v, %v, want %s", task, err, status)
	}
	return task
}

func TestNoOpOperationsDoNotNotifyCommitSubscribers(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	var notifications int
	s.SetCommitNotifier(func() { notifications++ })

	revision := publishTestRevision(t, s, "none", "initial")
	if notifications != 1 {
		t.Fatalf("notifications after publish = %d, want 1", notifications)
	}

	req := storage.Request{Workflow: "demo", Project: "sandbox", Key: "idem", Signature: "sig-1"}
	first, err := s.Submit(ctx, revision.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if notifications != 2 {
		t.Fatalf("notifications after first submit = %d, want 2", notifications)
	}

	// Deduplicated submit, idle expire, unpaused resume, and clean recover must not wake subscribers.
	if _, err := s.Submit(ctx, revision.ID, req); err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if notifications != 2 {
		t.Fatalf("spurious notifications on no-op calls: got %d, want 2", notifications)
	}

	claimed, err := s.Claim(ctx)
	if err != nil || claimed.ID != first.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if notifications != 3 {
		t.Fatalf("notifications after claim = %d, want 3", notifications)
	}
	if err := s.RecordAgentEvents(ctx, claimed.ID, claimed.AttemptID, nil); err != nil {
		t.Fatal(err)
	}
	if notifications != 3 {
		t.Fatalf("empty agent event batch notified subscribers: got %d, want 3", notifications)
	}
}
