package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// awaitGate claims the next task, advances it to step, and pauses it on a gate.
func awaitGate(t *testing.T, s *Store, step int, gate storage.Gate) (tasks.Task, tasks.Approval) {
	t.Helper()
	ctx := t.Context()
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range step {
		if err := s.Advance(ctx, task.ID, task.AttemptID, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if gate.Expires.IsZero() {
		gate.Expires = time.Now().Add(time.Hour)
	}
	if gate.Subject == nil {
		gate.Subject = json.RawMessage(`{}`)
	}
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, gate); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) == 0 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	return task, pending[len(pending)-1]
}

func TestClaimSerializesProjectsAndPrefersReadyWork(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	first := submitProjectTask(t, s, revision, "a")
	blocked := submitProjectTask(t, s, revision, "a")
	other := submitProjectTask(t, s, revision, "b")

	task, err := s.Claim(ctx)
	if err != nil || task.ID != first.ID {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	if err := s.PauseApproval(ctx, first.ID, task.AttemptID, storage.Gate{Hash: "h1", Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// The waiting task frees the slot, but the second task of its project stays queued.
	running, err := s.Claim(ctx)
	if err != nil || running.ID != other.ID {
		t.Fatalf("claim while project a waits = %+v, %v", running, err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim with the slot taken = %v", err)
	}
	if err := s.Finish(ctx, other.ID, running.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim with only a blocked task = %v", err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, "h1", tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	// A ready task keeps its project: it runs before the queued task behind it.
	ready, err := s.Claim(ctx)
	if err != nil || ready.ID != first.ID {
		t.Fatalf("claim ready = %+v, %v", ready, err)
	}
	if err := s.Finish(ctx, first.ID, ready.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Claim(ctx); err != nil || next.ID != blocked.ID {
		t.Fatalf("claim after the project finished = %+v, %v", next, err)
	}
}

func TestClaimRunsReadyWorkBeforeOlderQueuedTasks(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	one := submitProjectTask(t, s, revision, "a")
	queued := submitProjectTask(t, s, revision, "a") // blocked behind one
	two := submitProjectTask(t, s, revision, "b")
	gate := storage.Gate{Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}
	for i, id := range []string{one.ID, two.ID} {
		task, err := s.Claim(ctx)
		if err != nil || task.ID != id {
			t.Fatalf("claim %d = %+v, %v", i, task, err)
		}
		gate.Hash = "h" + id
		if err := s.PauseApproval(ctx, id, task.AttemptID, gate); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, pending[0].Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	task, err := s.Claim(ctx)
	if err != nil || task.ID != one.ID {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	if err := s.Finish(ctx, one.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	// The queued task is now eligible and older than task two once that is approved.
	if _, err := s.Decide(ctx, pending[1].ID, pending[1].Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(ctx)
	if err != nil || next.ID != two.ID {
		t.Fatalf("claim = %+v, want ready task %s before queued %s", next, two.ID, queued.ID)
	}
}

func TestRequestChangesReadiesTheRevisedStep(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, approval := awaitGate(t, s, 2, storage.Gate{Hash: "h1", Session: "sess-1", MaxRevisions: 1})
	if approval.MaxRevisions != 1 || approval.Revisions != 0 {
		t.Fatalf("approval = %+v", approval)
	}
	feedback := "rename the helper\nand add a test"
	if _, err := s.RequestChanges(ctx, approval.ID, "wrong", feedback, 1); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("wrong hash = %v", err)
	}
	for _, bad := range []struct {
		feedback string
		step     int
	}{{"", 1}, {strings.Repeat("x", tasks.MaxFeedbackBytes+1), 1}, {feedback, 2}, {feedback, -1}} {
		if _, err := s.RequestChanges(ctx, approval.ID, "h1", bad.feedback, bad.step); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("RequestChanges(%d bytes, step %d) = %v", len(bad.feedback), bad.step, err)
		}
	}
	got, err := s.RequestChanges(ctx, approval.ID, "h1", feedback, 1)
	if err != nil || got.State != tasks.ChangesRequested || got.Feedback != feedback {
		t.Fatalf("RequestChanges = %+v, %v", got, err)
	}
	stored, err := s.Approval(ctx, approval.ID)
	if err != nil || stored.State != tasks.ChangesRequested || stored.Feedback != feedback || stored.Revisions != 0 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	ready := assertStatus(t, s, task.ID, tasks.Ready)
	if ready.Step != 1 || ready.SessionID != "sess-1" {
		t.Fatalf("ready task = %+v", ready)
	}
	events, err := s.Events(ctx, task.ID, tasks.ApprovalChangesRequested)
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	var data struct {
		ApprovalID     string `json:"approval_id"`
		Revision       int    `json:"revision"`
		FeedbackLength int    `json:"feedback_length"`
	}
	if err := json.Unmarshal(events[0].Data, &data); err != nil || data.ApprovalID != approval.ID || data.Revision != 1 || data.FeedbackLength != len(feedback) {
		t.Fatalf("event data = %s, %v", events[0].Data, err)
	}
	if strings.Contains(string(events[0].Data), "helper") {
		t.Fatalf("event leaks the feedback: %s", events[0].Data)
	}
	claimed, err := s.Claim(ctx)
	if err != nil || claimed.ID != task.ID || claimed.Step != 1 || claimed.SessionID != "sess-1" {
		t.Fatalf("claim revision = %+v, %v", claimed, err)
	}
	if again := assertStatus(t, s, task.ID, tasks.Running); again.SessionID != "" {
		t.Fatalf("session outlived the claim: %+v", again)
	}
}

func TestRequestChangesStopsAtTheRevisionLimit(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, first := awaitGate(t, s, 1, storage.Gate{Hash: "h1", MaxRevisions: 1})
	if _, err := s.RequestChanges(ctx, first.ID, "h1", "again", 0); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.Claim(ctx)
	if err != nil || claimed.ID != task.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	// The revision runs the step again, so the next gate sits at the same step.
	if err := s.Advance(ctx, task.ID, claimed.AttemptID, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseApproval(ctx, task.ID, claimed.AttemptID, storage.Gate{Hash: "h2", Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour), MaxRevisions: 1}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 || pending[0].Revisions != 1 || pending[0].MaxRevisions != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := s.RequestChanges(ctx, pending[0].ID, "h2", "once more", 0); !errors.Is(err, storage.ErrRevisionLimit) || !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("beyond the limit = %v", err)
	}
	assertStatus(t, s, task.ID, tasks.AwaitingApproval)
	if still, err := s.Approval(ctx, pending[0].ID); err != nil || still.State != tasks.Pending {
		t.Fatalf("approval after refusal = %+v, %v", still, err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, "h2", tasks.Approve, ""); err != nil {
		t.Fatalf("approve after refusal: %v", err)
	}
}

func TestRequestChangesRefusesExpiredAndCancelledApprovals(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, approval := awaitGate(t, s, 1, storage.Gate{Hash: "h1", MaxRevisions: 2, Expires: time.Now().Add(20 * time.Millisecond)})
	time.Sleep(40 * time.Millisecond)
	if _, err := s.RequestChanges(ctx, approval.ID, "h1", "late", 0); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("expired = %v", err)
	}
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestChanges(ctx, approval.ID, "h1", "late", 0); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("cancelled = %v", err)
	}
}

// v4Store creates a store file at schema version 4 holding tasks and approvals.
func v4Store(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), schema+`
		ALTER TABLE tasks ADD COLUMN delivered_branch TEXT;
		ALTER TABLE tasks ADD COLUMN delivered_commit TEXT;
		`+migrateV4+`
		INSERT INTO revisions VALUES ('r', x'7b7d', 0);
		UPDATE hub SET revision = 'r';
		INSERT INTO tasks (revision, workflow, project, inputs, signature, status) VALUES
			('r', 'demo', 'repo', x'7b7d', '', 'succeeded'),
			('r', 'demo', 'repo', x'7b7d', '', 'awaiting_approval');
		INSERT INTO attempts VALUES ('a1', 't_0001', 0, 1, 2, 'succeeded'), ('a2', 't_0002', 0, 1, 2, 'awaiting_approval');
		INSERT INTO approvals (task_id, attempt_id, step, subject_hash, subject, state, expires_at) VALUES
			('t_0001', 'a1', 1, 'old', x'7b7d', 'approved', 5),
			('t_0002', 'a2', 1, 'hash', x'7b227265223a317d', 'pending', 9223372036854775807);
		INSERT INTO approvals (task_id, attempt_id, step, subject_hash, subject, state, expires_at)
			VALUES ('t_0001', 'a1', 1, 'gone', x'7b7d', 'rejected', 5);
		DELETE FROM approvals WHERE subject_hash = 'gone';
	`); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationFromVersionFourKeepsApprovalsAndSplitsTheSlotIndex(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v4.sqlite")
	v4Store(t, path)

	s := openTestStore(t, path)
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 5 {
		t.Fatalf("user_version = %d, %v", version, err)
	}
	rows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("foreign key violations after migration")
	}
	rows.Close()
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if got := pending[0]; got.ID != "ap_0002" || got.TaskID != "t_0002" || got.Hash != "hash" || string(got.Subject) != `{"re":1}` ||
		got.MaxRevisions != 2 || got.Revisions != 0 || got.Feedback != "" {
		t.Fatalf("migrated approval = %+v", got)
	}
	if old, err := s.Approval(ctx, "ap_0001"); err != nil || old.State != tasks.Approved {
		t.Fatalf("migrated approval = %+v, %v", old, err)
	}
	// The allocation high-water mark survives although the last row was deleted.
	var next string
	if err := s.db.QueryRowContext(ctx, `INSERT INTO approvals (task_id, attempt_id, step, subject_hash, subject, state, expires_at)
		VALUES ('t_0001', 'a1', 1, 'next', x'7b7d', 'expired', 5) RETURNING id`).Scan(&next); err != nil || next != "ap_0004" {
		t.Fatalf("next approval id = %q, %v", next, err)
	}
	// A task of the migrated waiting task's project stays queued.
	queued := submitProjectTask(t, s, tasks.Revision{ID: "r"}, "repo")
	var index string
	for _, name := range []string{"one_active_task", "one_running_task", "one_open_task_per_project", "one_pending_approval"} {
		err := s.db.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&index)
		if (name == "one_active_task") != errors.Is(err, sql.ErrNoRows) {
			t.Errorf("index %s: %v", name, err)
		}
	}
	// The migrated waiting task now holds no slot, so another project can run.
	other := submitProjectTask(t, s, tasks.Revision{ID: "r"}, "elsewhere")
	if got, err := s.Claim(ctx); err != nil || got.ID != other.ID {
		t.Fatalf("claim next to the migrated waiting task = %+v, %v (queued %s)", got, err, queued.ID)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approvals SET state = 'changes_requested' WHERE id = 'ap_0002'`); err != nil {
		t.Fatalf("changes_requested state: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'ready' WHERE id = 't_0001'`); err == nil {
		t.Error("two open tasks on one project were accepted")
	}
}

func TestHubStatusReportsTheRunningTaskBeforeWaitingOnes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	waiting := submitProjectTask(t, s, revision, "a")
	running := submitProjectTask(t, s, revision, "b")
	task, err := s.Claim(ctx)
	if err != nil || task.ID != waiting.ID {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: "h", Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	status, err := s.HubStatus(ctx)
	if err != nil || status.ActiveTask == nil || *status.ActiveTask != waiting.ID {
		t.Fatalf("status with only a waiting task = %+v, %v", status, err)
	}
	if next, err := s.Claim(ctx); err != nil || next.ID != running.ID {
		t.Fatalf("claim = %+v, %v", next, err)
	}
	status, err = s.HubStatus(ctx)
	if err != nil || status.ActiveTask == nil || *status.ActiveTask != running.ID || status.Queued != 0 {
		t.Fatalf("status with a running task = %+v, %v", status, err)
	}
}

func TestMigrationFromVersionFourRequeuesPausedTasksThatShareAProject(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v4.sqlite")
	v4Store(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Schema 4 allowed paused tasks next to other open work on the same project.
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (revision, workflow, project, inputs, signature, status, resume_at, session_id) VALUES
		('r', 'demo', 'repo', x'7b7d', '', 'paused_quota', 1, 's3'),
		('r', 'demo', 'solo', x'7b7d', '', 'paused_quota', 1, 's4'),
		('r', 'demo', 'solo', x'7b7d', '', 'paused_quota', 1, 's5')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := openTestStore(t, path)
	want := map[string]tasks.Status{"t_0002": tasks.AwaitingApproval, "t_0003": tasks.Queued, "t_0004": tasks.PausedQuota, "t_0005": tasks.Queued}
	for id, status := range want {
		task, err := s.Get(ctx, id)
		if err != nil || task.Status != status {
			t.Errorf("%s = %s, %v; want %s", id, task.Status, err, status)
		}
	}
	var session string
	if err := s.db.QueryRowContext(ctx, "SELECT session_id FROM tasks WHERE id = 't_0003'").Scan(&session); err != nil || session != "s3" {
		t.Errorf("requeued task session = %q, %v", session, err)
	}
}
