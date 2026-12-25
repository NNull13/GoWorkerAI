package sqlite

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestRequestChangesReadiesTheRevisedStep(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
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
	revision := publishTestRevision(t, s, "{}")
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
	if err := s.Advance(ctx, task.ID, claimed.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); err != nil {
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
	revision := publishTestRevision(t, s, "{}")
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

func TestAdvanceKeepsOrClearsTheReviseSession(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	advance := func(session *string) tasks.Task {
		t.Helper()
		if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`), ReviseSession: session}); err != nil {
			t.Fatal(err)
		}
		return assertStatus(t, s, task.ID, tasks.Running)
	}
	checkpoint := "dev:ada:sess-1"
	if got := advance(&checkpoint); got.ReviseSession != checkpoint {
		t.Fatalf("set checkpoint = %q, want %q", got.ReviseSession, checkpoint)
	}
	if got := advance(nil); got.ReviseSession != checkpoint {
		t.Fatalf("nil ReviseSession changed the checkpoint to %q", got.ReviseSession)
	}
	empty := ""
	if got := advance(&empty); got.ReviseSession != "" {
		t.Fatalf("empty ReviseSession left the checkpoint %q", got.ReviseSession)
	}
}

func TestApprovalClearsTheReviseSessionBeforeTheTaskFinishes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := "dev:ada:sess-1"
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`), ReviseSession: &checkpoint}); err != nil {
		t.Fatal(err)
	}
	hash := testHash("h1")
	gate := storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}
	if err := s.PauseApproval(ctx, task.ID, task.AttemptID, gate); err != nil {
		t.Fatal(err)
	}
	if waiting := assertStatus(t, s, task.ID, tasks.AwaitingApproval); waiting.ReviseSession != checkpoint {
		t.Fatalf("the gate dropped the checkpoint: %+v", waiting)
	}
	pending, err := s.Approvals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := s.Decide(ctx, pending[0].ID, hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	if ready := assertStatus(t, s, task.ID, tasks.Ready); ready.ReviseSession != "" {
		t.Fatalf("approved task kept the checkpoint %q", ready.ReviseSession)
	}
}
