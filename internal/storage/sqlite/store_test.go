package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func testHash(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

func TestPublishAndSubmitAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run store?#.sqlite")
	left := openTestStore(t, path)
	right := openTestStore(t, path)
	initial := publishTestRevision(t, left, `{"v":"initial"}`)
	request := storage.Request{Workflow: "demo", Project: "sandbox", Key: "one", Signature: testHash("original")}
	first, err := left.Submit(ctx, initial.ID, request)
	if err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 2)
	for i, s := range []*Store{left, right} {
		go func() {
			snapshots := []string{`{"v":"left"}`, `{"v":"right"}`}
			_, err := s.Publish(ctx, initial.ID, []byte(snapshots[i]), storage.DispatchLimits{MaxSlots: 1})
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
	if err != nil || string(old.Data) != `{"v":"initial"}` {
		t.Fatalf("original revision = %+v, %v", old, err)
	}
	duplicate, err := right.Submit(ctx, "unused", request)
	if err != nil || duplicate.ID != first.ID || duplicate.Revision != initial.ID || !duplicate.Deduplicated {
		t.Fatalf("duplicate = %+v, %v", duplicate, err)
	}
	request.Signature = testHash("changed")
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
	revision := publishTestRevision(t, s, `{"v":"initial"}`)
	first := submitTestTask(t, s, revision)
	second := submitTestTask(t, s, revision)
	running, err := s.Claim(ctx)
	if err != nil || running.ID != first.ID {
		t.Fatalf("claim = %+v, %v", running, err)
	}
	if err := s.Advance(ctx, first.ID, running.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{"artifact":"one"}`)}); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	gateHash := testHash("test-hash")
	if err := s.PauseApproval(ctx, first.ID, running.AttemptID, storage.Gate{Hash: gateHash, Subject: json.RawMessage(`{"review":1}`), Expires: expires}); err != nil {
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
	if _, err := s.Decide(ctx, approval.ID, testHash("wrong-hash"), tasks.Approve, ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("wrong hash decision = %v", err)
	}
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, "unknown", ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("invalid decision error = %v", err)
	}
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "looks good"); err != nil {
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
	if err := s.Advance(ctx, first.ID, running.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); !errors.Is(err, storage.ErrConflict) {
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
	// Resuming releases no project: the interruption still holds its own.
	if task, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim of a held project after resume = %+v, %v", task, err)
	}
	events, err := s.Events(ctx, first.ID)
	if err != nil || len(events) != 7 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if events[2].Kind != "step_completed" || events[2].Step != 0 || string(events[2].Data) != `{"artifact":"one"}` {
		t.Fatalf("unexpected step event %+v", events[2])
	}
	if _, err := s.Reconcile(ctx, first.ID, "discard", nil); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(ctx)
	if err != nil || next.ID != second.ID {
		t.Fatalf("claim after reconcile = %+v, %v", next, err)
	}
}

func TestCancelExpireAndSupersede(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, `{"v":"initial"}`)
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
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); !errors.Is(err, storage.ErrCancelRequested) {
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
	now := time.Now().Truncate(time.Millisecond)
	oldHash := testHash("old")
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: oldHash, Subject: json.RawMessage(`{}`), Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if err := s.Supersede(ctx, pending[0].ID, oldHash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, oldHash, tasks.Approve, ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("superseded decision = %v", err)
	}
	task, err = s.Claim(ctx)
	if err != nil || task.ID != waiting.ID || task.Step != 0 {
		t.Fatalf("claim superseded gate = %+v, %v", task, err)
	}
	newHash := testHash("new")
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: newHash, Subject: json.RawMessage(`{}`), Expires: now}); err != nil {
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
	revision := publishTestRevision(t, s, `{"v":"initial"}`)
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

func TestWriteRollsBackWhenDiskIsFull(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	ctx := t.Context()
	if _, err := s.db.ExecContext(ctx, "CREATE TABLE disk_full_test (data BLOB); INSERT INTO disk_full_test VALUES ('saved')"); err != nil {
		t.Fatal(err)
	}
	// Limit the writer to its current database size to get SQLITE_FULL without filling the disk.
	if _, err := s.db.ExecContext(ctx, "PRAGMA max_page_count = 1"); err != nil {
		t.Fatal(err)
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE disk_full_test SET data = 'unsaved'"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO disk_full_test VALUES (zeroblob(1048576))")
		return err
	})
	if !errors.Is(err, storage.ErrDiskFull) {
		t.Fatalf("write error = %v, want ErrDiskFull", err)
	}
	var data string
	if err := s.readDB.QueryRowContext(ctx, "SELECT data FROM disk_full_test").Scan(&data); err != nil || data != "saved" {
		t.Fatalf("existing row = %q, %v", data, err)
	}
}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// publishTestRevision publishes data as the first revision.
func publishTestRevision(t *testing.T, s *Store, data string) tasks.Revision {
	t.Helper()
	revision, err := s.Publish(context.Background(), "none", []byte(data), storage.DispatchLimits{MaxSlots: 1})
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
	task, err := s.Submit(context.Background(), revision.ID, storage.Request{
		Workflow:  "demo",
		Project:   project,
		Signature: testHash(project + ":demo"),
	})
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

	revision := publishTestRevision(t, s, `{"v":"initial"}`)
	if notifications != 1 {
		t.Fatalf("notifications after publish = %d, want 1", notifications)
	}

	req := storage.Request{Workflow: "demo", Project: "sandbox", Key: "idem", Signature: testHash("sig-1")}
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

func TestAuditFixesLimitsAndReadPool(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "db.sqlite"))
	rev := publishTestRevision(t, s, "{}")
	if _, err := s.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "p", Signature: testHash("x"), Inputs: make([]byte, (128<<10)+1)}); err == nil {
		t.Fatal("oversized inputs accepted")
	}
	if _, err := s.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "p", Signature: testHash("x"), Key: string(make([]byte, 129))}); err == nil {
		t.Fatal("oversized request_key accepted")
	}
	submitTestTask(t, s, rev)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: make([]byte, (64<<10)+1)}); err == nil {
		t.Fatal("oversized evidence accepted")
	}
	if err = s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: testHash("g"), Subject: make([]byte, (256<<10)+1), Expires: time.Now().Add(time.Minute)}); err == nil {
		t.Fatal("oversized subject accepted")
	}
	if _, err = s.readDB.ExecContext(ctx, "DELETE FROM tasks"); err == nil {
		t.Fatal("reader accepted write")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = s.Get(ctx, task.ID); err != nil {
		t.Fatalf("read during writer transaction: %v", err)
	}
}

func TestAuditFixesQuotaFieldsAndClock(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	now := time.Unix(100, 0).UTC()
	if err := s.PauseTask(ctx, task.ID, task.AttemptID, now, "session", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadyPaused(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, task.ID, tasks.Ready); !got.ResumeAt.IsZero() {
		t.Fatal(got.ResumeAt)
	}
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !task.ResumeAt.IsZero() {
		t.Fatal(task.ResumeAt)
	}
	if err = s.PauseTask(ctx, task.ID, task.AttemptID, now, "session", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	got := assertStatus(t, s, task.ID, tasks.Cancelled)
	if !got.ResumeAt.IsZero() || got.SessionID != "" {
		t.Fatalf("terminal: %+v", got)
	}
	s.SetClock(func() time.Time { return now })
	task = claimTestTask(t, s)
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	h := testHash("h")
	if err = s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: h, Subject: json.RawMessage(`{}`), Expires: now.Add(time.Minute), MaxRevisions: 2}); err != nil {
		t.Fatal(err)
	}
	approvals, err := s.Approvals(ctx)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("approvals %v %v", approvals, err)
	}
	if _, err = s.RequestChanges(ctx, approvals[0].ID, h, "feedback", 0); err != nil {
		t.Fatal(err)
	}
}

func TestAuditFixesRecoverAndExpireAll(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
	a := submitProjectTask(t, s, rev, "a")
	b := submitProjectTask(t, s, rev, "b")
	if _, err := s.db.ExecContext(ctx, `UPDATE hub_state SET max_slots = 2`); err != nil {
		t.Fatal(err)
	}
	ca, err := s.Claim(ctx)
	if err != nil || ca.ID != a.ID {
		t.Fatalf("claim a = %+v, %v", ca, err)
	}
	cb, err := s.Claim(ctx)
	if err != nil || cb.ID != b.ID {
		t.Fatalf("claim b = %+v, %v", cb, err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, a.ID, tasks.Interrupted)
	assertStatus(t, s, b.ID, tasks.Interrupted)

	c := submitProjectTask(t, s, rev, "c")
	d := submitProjectTask(t, s, rev, "d")
	if err := s.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	cc, err := s.Claim(ctx)
	if err != nil || cc.ID != c.ID {
		t.Fatalf("claim c = %+v, %v", cc, err)
	}
	cd, err := s.Claim(ctx)
	if err != nil || cd.ID != d.ID {
		t.Fatalf("claim d = %+v, %v", cd, err)
	}
	expires := time.Unix(1, 0).UTC()
	if err := s.PauseApproval(ctx, c.ID, cc.AttemptID, storage.Gate{Hash: testHash("c"), Subject: json.RawMessage(`{}`), Expires: expires}); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseApproval(ctx, d.ID, cd.AttemptID, storage.Gate{Hash: testHash("d"), Subject: json.RawMessage(`{}`), Expires: expires}); err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, time.Unix(2, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, c.ID, tasks.Failed)
	assertStatus(t, s, d.ID, tasks.Failed)
	for _, id := range []string{c.ID, d.ID} {
		events, err := s.Events(ctx, id, tasks.ApprovalExpired)
		if err != nil || len(events) != 1 {
			t.Fatalf("%s events %v %v", id, events, err)
		}
	}
}

func TestAuditFixesScopedNotificationsAndTaskStatuses(t *testing.T) {
	s := openTestStore(t, ":memory:")
	var notified []string
	s.SetScopedCommitNotifier(func(ids []string) { notified = append(notified, ids...) })
	rev := publishTestRevision(t, s, "{}")
	task := submitTestTask(t, s, rev)
	statuses, err := s.TaskStatuses(t.Context())
	if err != nil || statuses[task.ID] != tasks.Queued {
		t.Fatalf("statuses %v, %v", statuses, err)
	}
	if len(notified) != 2 || notified[0] != "" || notified[1] != task.ID {
		t.Fatalf("notifications %q", notified)
	}
}

func TestConcurrentFollowUpLimit(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, rev, "parent")
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "child", Signature: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Source: "agent", ParentTaskID: parent.ID, FollowUpLimit: 1})
			results <- err
		}()
	}
	successes, limits := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			successes++
		} else if errors.Is(err, storage.ErrFollowUpLimit) {
			limits++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || limits != 1 {
		t.Fatalf("successes=%d limits=%d", successes, limits)
	}
}

func TestTaskLineageAndChildKeys(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, rev, "parent")
	if parent.Source != "operator" || parent.ParentID != "" {
		t.Fatalf("parent = %+v", parent)
	}
	request := storage.Request{Workflow: "demo", Project: "child", Key: "child/" + parent.ID + "/a", Signature: strings.Repeat("a", 64), Source: "agent", ParentTaskID: parent.ID, FollowUpLimit: 1}
	child, err := s.Submit(ctx, rev.ID, request)
	if err != nil || child.Source != "agent" || child.ParentID != parent.ID || child.Deduplicated {
		t.Fatalf("child = %+v, %v", child, err)
	}
	// The same key returns the child before the limit is counted.
	again, err := s.Submit(ctx, rev.ID, request)
	if err != nil || again.ID != child.ID || !again.Deduplicated || again.ParentID != parent.ID {
		t.Fatalf("retried child = %+v, %v", again, err)
	}
	request.Key, request.Signature = "child/"+parent.ID+"/b", strings.Repeat("b", 64)
	if _, err := s.Submit(ctx, rev.ID, request); !errors.Is(err, storage.ErrFollowUpLimit) {
		t.Fatalf("second child err = %v", err)
	}
	if got, err := s.Get(ctx, child.ID); err != nil || got.ParentID != parent.ID || got.Source != "agent" {
		t.Fatalf("get child = %+v, %v", got, err)
	}
	if children, err := s.Children(ctx, parent.ID); err != nil || !slices.Equal(children, []string{child.ID}) {
		t.Fatalf("children = %v, %v", children, err)
	}
	if children, err := s.Children(ctx, child.ID); err != nil || len(children) != 0 {
		t.Fatalf("grandchildren = %v, %v", children, err)
	}
}

func TestPublishDispatchLimits(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	limits := storage.DispatchLimits{MaxSlots: 2, MaxParallel: map[string]int{"a": 2, "b": 2}}
	revision, err := s.Publish(ctx, "none", []byte(`{}`), limits)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		submitProjectTask(t, s, revision, "a")
	}
	first, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PauseApproval(ctx, first.ID, first.AttemptID, storage.Gate{
		Hash: testHash("dispatch"), Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	data := []byte(`{"updated":true}`)
	for _, tt := range []struct {
		name    string
		limits  storage.DispatchLimits
		message string
	}{
		{"leased slot", storage.DispatchLimits{MaxSlots: 1, MaxParallel: limits.MaxParallel}, "max_slots 1 is below leased slot 2"},
		{"project shrink", storage.DispatchLimits{MaxSlots: 2, MaxParallel: map[string]int{"a": 1}}, "projects.a.max_parallel 1 is below 2 reservations"},
		{"project removed", storage.DispatchLimits{MaxSlots: 2}, "projects.a.max_parallel 1 is below 2 reservations"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.Publish(ctx, revision.ID, data, tt.limits); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("Publish = %v, want conflict containing %q", err, tt.message)
			}
			if active, err := s.Active(ctx); err != nil || active.ID != revision.ID {
				t.Fatalf("active revision after conflict = %s, %v", active.ID, err)
			}
			var slots, a, b int
			if err := s.readDB.QueryRowContext(ctx, `SELECT max_slots,
				(SELECT max_parallel FROM project_dispatch_limits WHERE project = 'a'),
				(SELECT max_parallel FROM project_dispatch_limits WHERE project = 'b')
				FROM hub_state`).Scan(&slots, &a, &b); err != nil || slots != 2 || a != 2 || b != 2 {
				t.Fatalf("limits after conflict = %d, %d, %d, %v", slots, a, b, err)
			}
		})
	}

	if err := s.Finish(ctx, second.ID, second.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	next, err := s.Publish(ctx, revision.ID, data, storage.DispatchLimits{MaxSlots: 1, MaxParallel: map[string]int{"a": 1}})
	if err != nil {
		t.Fatal(err)
	}
	var slots, rows, limit int
	if err := s.readDB.QueryRowContext(ctx, `SELECT max_slots,
		(SELECT COUNT(*) FROM project_dispatch_limits),
		(SELECT max_parallel FROM project_dispatch_limits WHERE project = 'a')
		FROM hub_state WHERE active_revision_id = ?`, next.ID).Scan(&slots, &rows, &limit); err != nil || slots != 1 || rows != 1 || limit != 1 {
		t.Fatalf("published limits = %d, %d, %d, %v", slots, rows, limit, err)
	}
}

func TestBootstrapPragmasFileModeAndUnsupportedVersion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("file mode = %o, want 0600", mode)
	}

	var appID, version, autoVacuum, synchronous int
	var journalMode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatal(err)
	}
	if appID != 1196900681 || version != schemaVersion || autoVacuum != 2 || journalMode != "wal" || synchronous != 1 {
		t.Fatalf("pragmas: appID=%d version=%d auto_vacuum=%d journal_mode=%q synchronous=%d",
			appID, version, autoVacuum, journalMode, synchronous)
	}

	oldPath := filepath.Join(t.TempDir(), "old.sqlite")
	raw, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA application_id = 1196900681; PRAGMA user_version = 2; CREATE TABLE old_state (id INTEGER)"); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(oldPath)
	if err == nil || !strings.Contains(err.Error(), "state store schema is not supported: move the state directory aside and start again") {
		t.Fatalf("unsupported schema error = %v", err)
	}
}

func TestExplainQueryPlansUseADRIndexes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	plans := []struct {
		name  string
		query string
		index string
		args  []any
	}{
		{
			name: "Claim",
			query: `SELECT ` + taskColumns + ` ` + taskFrom + `
				WHERE t.status IN ('ready', 'queued')
				AND (t.status = 'ready' OR NOT EXISTS (
					SELECT 1 FROM tasks unfinished WHERE unfinished.project = t.project
					AND unfinished.status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused')
				)) ORDER BY t.status = 'ready' DESC, t.id LIMIT 1`,
			index: "tasks_dispatch",
		},
		{
			name:  "Reservations of a project",
			query: "SELECT COUNT(*) FROM tasks unfinished WHERE unfinished.project = ? AND " + holdsProject,
			index: "tasks_open_by_project",
			args:  []any{"repo"},
		},
		{
			name:  "ListPage",
			query: taskPageQuery,
			index: "tasks_dispatch",
			args:  []any{int64(1000), 201},
		},
		{
			name:  "ListPage superseded",
			query: taskPageQuery,
			index: "tasks_workflow_project",
			args:  []any{int64(1000), 201},
		},
		{
			name:  "DuePaused",
			query: "SELECT " + taskColumns + " FROM tasks t INDEXED BY tasks_due_paused LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'paused' AND t.resume_at <= ? ORDER BY t.resume_at, t.id",
			index: "tasks_due_paused",
			args:  []any{int64(1000)},
		},
		{
			name:  "DueWakes",
			query: "SELECT " + taskColumns + " FROM tasks t INDEXED BY tasks_waiting LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'waiting' ORDER BY t.id",
			index: "tasks_waiting",
		},
		{
			name:  "Expire",
			query: "SELECT " + approvalColumns + " FROM approvals WHERE state = 'pending' AND expires_at <= ?",
			index: "approvals_expiry",
			args:  []any{int64(1000)},
		},
		{
			name:  "ApprovalRevisionCount",
			query: "SELECT " + approvalColumns + " FROM approvals WHERE id = ?",
			index: "approvals_gate",
			args:  []any{int64(1)},
		},
		{
			name:  "RestoreMilestones",
			query: "SELECT seq, kind, step, data, created_at FROM events WHERE task_id = ? AND ephemeral = 0 AND kind IN (?) ORDER BY seq",
			index: "events_milestones",
			args:  []any{int64(1), "step_completed"},
		},
		{
			name:  "NextFinished",
			query: "SELECT t.id " + taskFrom + " " + nextFinished,
			index: "SEARCH e USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)",
			args:  []any{int64(1), int64(9), "demo", "repo", `["succeeded"]`},
		},
		{
			name:  "UsageSince",
			query: "SELECT u.task_id, a.attempt_no, u.profile, u.provider FROM step_usage u JOIN attempts a ON a.id = u.attempt_id WHERE u.started_at >= ? GROUP BY u.task_id, a.attempt_no, u.profile, u.provider",
			index: "step_usage_started",
			args:  []any{int64(1000)},
		},
	}

	for _, p := range plans {
		t.Run(p.name, func(t *testing.T) {
			rows, err := s.readDB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+p.query, p.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var details []string
			found := false
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
				if strings.Contains(detail, p.index) {
					found = true
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !found {
				t.Fatalf("plan for %s does not use index %s; got: %s", p.name, p.index, strings.Join(details, " | "))
			}
		})
	}
}

func TestSlotsAllocationAndProjectSerialization(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
	a1 := submitProjectTask(t, s, rev, "proj-a")
	a2 := submitProjectTask(t, s, rev, "proj-a")
	b1 := submitProjectTask(t, s, rev, "proj-b")

	c1, err := s.Claim(ctx)
	if err != nil || c1.ID != a1.ID {
		t.Fatalf("claim 1 = %+v, %v", c1, err)
	}
	var slotID int
	if err := s.db.QueryRowContext(ctx, "SELECT slot_id FROM slots WHERE task_id = ?", c1.Seq).Scan(&slotID); err != nil || slotID != 1 {
		t.Fatalf("slot_id = %d, %v", slotID, err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("second claim with max_slots=1 = %v", err)
	}
	if err := s.Finish(ctx, c1.ID, c1.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	var slotCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM slots").Scan(&slotCount); err != nil || slotCount != 0 {
		t.Fatalf("slots after finish = %d, %v", slotCount, err)
	}

	if _, err := s.db.ExecContext(ctx, "UPDATE hub_state SET max_slots = 2"); err != nil {
		t.Fatal(err)
	}
	c2, err := s.Claim(ctx)
	if err != nil || c2.ID != a2.ID {
		t.Fatalf("claim a2 = %+v, %v", c2, err)
	}
	c3, err := s.Claim(ctx)
	if err != nil || c3.ID != b1.ID {
		t.Fatalf("claim b1 = %+v, %v", c3, err)
	}
	a3 := submitProjectTask(t, s, rev, "proj-a")
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim with slots full = %v", err)
	}
	if err := s.Finish(ctx, c3.ID, c3.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	// Slot 2 is free, but proj-a still has a2 running, so a3 must not claim.
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("same-project task claimed while sibling running: %v (a3=%s)", err, a3.ID)
	}
}

func TestCheckBackstops(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
	task := submitTestTask(t, s, rev)

	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET resume_at = 12345 WHERE id = ?", task.Seq); err == nil {
		t.Fatal("CHECK allowed resume_at on queued task")
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status = 'succeeded', finished_at = NULL WHERE id = ?", task.Seq); err == nil {
		t.Fatal("CHECK allowed terminal status without finished_at")
	}
}

func TestIDCodecOrderingAndMalformed(t *testing.T) {
	if got := formatID(taskPrefix, 1); got != "t_0001" {
		t.Fatalf("formatID(1) = %q", got)
	}
	if got := formatID(taskPrefix, 10000); got != "t_10000" {
		t.Fatalf("formatID(10000) = %q", got)
	}
	n1, err := parseID(taskPrefix, "t_0001")
	if err != nil || n1 != 1 {
		t.Fatalf("parseID(t_0001) = %d, %v", n1, err)
	}
	n2, err := parseID(taskPrefix, "t_10000")
	if err != nil || n2 != 10000 {
		t.Fatalf("parseID(t_10000) = %d, %v", n2, err)
	}
	for _, bad := range []string{"", "t_", "t_0", "t_-1", "t_abc", "ap_0001", "t_0001x", " t_0001", "t_0001 "} {
		if _, err := parseID(taskPrefix, bad); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("parseID(%q) error = %v, want ErrNotFound", bad, err)
		}
	}

	s := openTestStore(t, ":memory:")
	if _, err := s.Get(t.Context(), "not-an-id"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Get malformed id = %v, want ErrNotFound", err)
	}
	if _, err := s.Approval(t.Context(), "t_0001"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Approval malformed id = %v, want ErrNotFound", err)
	}
}

func TestEphemeralEventsAndReconciledAt(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := openTestStore(t, ":memory:")
	s.SetClock(func() time.Time { return now })
	rev := publishTestRevision(t, s, "{}")
	task := submitTestTask(t, s, rev)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = s.RecordAgentEvents(ctx, task.ID, claimed.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: json.RawMessage(`{"text":"hi"}`)},
		{Kind: tasks.AgentToolCall, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentToolResult, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentFileChange, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentUsage, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentNote, Data: json.RawMessage(`{}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.readDB.QueryContext(ctx, "SELECT kind, ephemeral, attempt_id FROM events WHERE task_id = ? ORDER BY seq", task.Seq)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind tasks.EventKind
		var eph int
		var attemptID sql.NullInt64
		if err := rows.Scan(&kind, &eph, &attemptID); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case tasks.AgentMessage, tasks.AgentToolCall, tasks.AgentToolResult, tasks.AgentFileChange, tasks.AgentUsage:
			if eph != 1 || !attemptID.Valid {
				t.Errorf("kind %s: ephemeral=%d attempt_id=%+v", kind, eph, attemptID)
			}
		default:
			if eph != 0 {
				t.Errorf("kind %s: ephemeral=%d, want 0", kind, eph)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx, task.ID, "keep", nil); err != nil {
		t.Fatal(err)
	}
	var reconciledAt sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, "SELECT reconciled_at FROM tasks WHERE id = ?", task.Seq).Scan(&reconciledAt); err != nil {
		t.Fatal(err)
	}
	if !reconciledAt.Valid || reconciledAt.Int64 != now.UnixMilli() {
		t.Fatalf("reconciled_at = %+v, want %d", reconciledAt, now.UnixMilli())
	}
}

// A write must not read the whole log to learn which tasks it changed. The plan
// says so whatever the speed of the machine.
func TestCommittedTasksReadsOnlyNewEvents(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.sqlite"))
	var id, parent, unused int
	var plan string
	if err := s.db.QueryRowContext(t.Context(), "EXPLAIN QUERY PLAN "+committedTasks, 1).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH events USING INTEGER PRIMARY KEY") {
		t.Fatalf("plan = %q, want a search by seq", plan)
	}
}
