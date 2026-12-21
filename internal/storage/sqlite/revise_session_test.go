package sqlite

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestAdvanceKeepsOrClearsTheReviseSession(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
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
	revision := publishTestRevision(t, s, "none", "{}")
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
