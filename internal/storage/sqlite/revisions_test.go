package sqlite

import (
	"encoding/json"
	"errors"
	"slices"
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
	h1 := testHash("h1")
	if err := s.PauseApproval(ctx, first.ID, task.AttemptID, storage.Gate{Hash: h1, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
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
	if _, err := s.Decide(ctx, pending[0].ID, h1, tasks.Approve, ""); err != nil {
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

func TestClaimRunsOldestEligibleTask(t *testing.T) {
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
		gate.Hash = testHash("h" + id)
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
	if err != nil || next.ID != queued.ID {
		t.Fatalf("claim = %+v, want queued task %s before ready %s", next, queued.ID, two.ID)
	}
}

func TestRequestChangesReadiesTheRevisedStep(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	h1 := testHash("h1")
	task, approval := awaitGate(t, s, 2, storage.Gate{Hash: h1, Session: "sess-1", MaxRevisions: 1})
	if approval.MaxRevisions != 1 || approval.Revisions != 0 {
		t.Fatalf("approval = %+v", approval)
	}
	feedback := "rename the helper\nand add a test"
	if _, err := s.RequestChanges(ctx, approval.ID, testHash("wrong"), feedback, 1); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("wrong hash = %v", err)
	}
	for _, bad := range []struct {
		feedback string
		step     int
	}{{"", 1}, {strings.Repeat("x", tasks.MaxFeedbackBytes+1), 1}, {feedback, 2}, {feedback, -1}} {
		if _, err := s.RequestChanges(ctx, approval.ID, h1, bad.feedback, bad.step); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("RequestChanges(%d bytes, step %d) = %v", len(bad.feedback), bad.step, err)
		}
	}
	got, err := s.RequestChanges(ctx, approval.ID, h1, feedback, 1)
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
	h1 := testHash("h1")
	task, first := awaitGate(t, s, 1, storage.Gate{Hash: h1, MaxRevisions: 1})
	if _, err := s.RequestChanges(ctx, first.ID, h1, "again", 0); err != nil {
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
	h2 := testHash("h2")
	if err := s.PauseApproval(ctx, task.ID, claimed.AttemptID, storage.Gate{Hash: h2, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour), MaxRevisions: 1}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 || pending[0].Revisions != 1 || pending[0].MaxRevisions != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := s.RequestChanges(ctx, pending[0].ID, h2, "once more", 0); !errors.Is(err, storage.ErrRevisionLimit) || !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("beyond the limit = %v", err)
	}
	assertStatus(t, s, task.ID, tasks.AwaitingApproval)
	if still, err := s.Approval(ctx, pending[0].ID); err != nil || still.State != tasks.Pending {
		t.Fatalf("approval after refusal = %+v, %v", still, err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, h2, tasks.Approve, ""); err != nil {
		t.Fatalf("approve after refusal: %v", err)
	}
}

func TestRequestChangesRefusesExpiredAndCancelledApprovals(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	h1 := testHash("h1")
	task, approval := awaitGate(t, s, 1, storage.Gate{Hash: h1, MaxRevisions: 2, Expires: time.Now().Add(20 * time.Millisecond)})
	time.Sleep(40 * time.Millisecond)
	if _, err := s.RequestChanges(ctx, approval.ID, h1, "late", 0); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("expired = %v", err)
	}
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestChanges(ctx, approval.ID, h1, "late", 0); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("cancelled = %v", err)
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
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: testHash("h"), Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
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

func TestHubStatusListsEverySlotHolder(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	idle, err := s.HubStatus(ctx)
	if err != nil || idle.ActiveTasks == nil || len(idle.ActiveTasks) != 0 || idle.ActiveTask != nil || idle.MaxSlots != 1 {
		t.Fatalf("idle status = %+v, %v", idle, err)
	}
	rev := publishTestRevision(t, s, "none", "{}")
	if _, err := s.db.ExecContext(ctx, `UPDATE hub_state SET max_slots = 3`); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, project := range []string{"a", "b", "c", "d"} {
		ids = append(ids, submitProjectTask(t, s, rev, project).ID)
	}
	for range 3 {
		if _, err := s.Claim(ctx); err != nil {
			t.Fatal(err)
		}
	}
	status, err := s.HubStatus(ctx)
	if err != nil || !slices.Equal(status.ActiveTasks, ids[:3]) || status.MaxSlots != 3 || status.Queued != 1 ||
		status.ActiveTask == nil || *status.ActiveTask != ids[0] {
		t.Fatalf("status = %+v, %v", status, err)
	}
	// Free the first slot: the lowest holder is now the legacy projection and slot order stays ascending.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM slots WHERE slot_id = (SELECT MIN(slot_id) FROM slots)`); err != nil {
		t.Fatal(err)
	}
	status, err = s.HubStatus(ctx)
	if err != nil || !slices.Equal(status.ActiveTasks, ids[1:3]) || *status.ActiveTask != ids[1] {
		t.Fatalf("status after release = %+v, %v", status, err)
	}
}

func TestConcurrentClaimsRespectProjectReservation(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "none", "{}")
	if _, err := s.db.ExecContext(ctx, `UPDATE hub_state SET max_slots = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO project_dispatch_limits(project, max_parallel) VALUES ('a', 2)`); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		submitProjectTask(t, s, rev, "a")
	}
	submitProjectTask(t, s, rev, "b")
	results := make(chan tasks.Task, 32)
	errs := make(chan error, 32)
	for range 32 {
		go func() {
			task, err := s.Claim(ctx)
			if err != nil {
				errs <- err
				return
			}
			results <- task
		}()
	}
	var claimed []tasks.Task
	for range 32 {
		select {
		case task := <-results:
			claimed = append(claimed, task)
		case err := <-errs:
			if !errors.Is(err, storage.ErrNotFound) {
				t.Fatal(err)
			}
		}
	}
	var leases, distinctSlots, distinctAttempts int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*), count(DISTINCT slot_id), count(DISTINCT attempt_id) FROM slots").Scan(&leases, &distinctSlots, &distinctAttempts); err != nil {
		t.Fatal(err)
	}
	if leases != 3 || distinctSlots != 3 || distinctAttempts != 3 {
		t.Fatalf("leases = %d, distinct slots = %d, distinct attempts = %d", leases, distinctSlots, distinctAttempts)
	}
	seen := map[string]bool{}
	var a int
	for _, task := range claimed {
		if seen[task.ID] {
			t.Fatalf("duplicate claim %s", task.ID)
		}
		seen[task.ID] = true
		if task.Project == "a" {
			a++
		}
	}
	if len(claimed) != 3 || a != 2 {
		t.Fatalf("claims = %+v", claimed)
	}
	for _, task := range claimed {
		if task.Project == "a" {
			if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	next, err := s.Claim(ctx)
	if err != nil || next.Project != "a" || seen[next.ID] {
		t.Fatalf("next = %+v, %v", next, err)
	}
}
