package sqlite

import (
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

// awaitGate claims the next task, advances it to step, and pauses it on a gate.
func awaitGate(t *testing.T, s *Store, step int, gate storage.Gate) (tasks.Task, tasks.Approval) {
	t.Helper()
	ctx := t.Context()
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range step {
		if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); err != nil {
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
	revision := publishTestRevision(t, s, "{}")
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
	revision := publishTestRevision(t, s, "{}")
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

func TestHubStatusReportsTheRunningTaskBeforeWaitingOnes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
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
	if err != nil || len(status.ActiveTasks) != 0 {
		t.Fatalf("status with only a waiting task = %+v, %v", status, err)
	}
	if next, err := s.Claim(ctx); err != nil || next.ID != running.ID {
		t.Fatalf("claim = %+v, %v", next, err)
	}
	status, err = s.HubStatus(ctx)
	if err != nil || !slices.Equal(status.ActiveTasks, []string{running.ID}) || status.Queued != 0 {
		t.Fatalf("status with a running task = %+v, %v", status, err)
	}
}

func TestHubStatusListsEverySlotHolder(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	idle, err := s.HubStatus(ctx)
	if err != nil || idle.ActiveTasks == nil || len(idle.ActiveTasks) != 0 || idle.MaxSlots != 1 {
		t.Fatalf("idle status = %+v, %v", idle, err)
	}
	rev := publishTestRevision(t, s, "{}")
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
	if err != nil || !slices.Equal(status.ActiveTasks, ids[:3]) || status.MaxSlots != 3 || status.Queued != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	// Free the first slot: slot order stays ascending.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM slots WHERE slot_id = (SELECT MIN(slot_id) FROM slots)`); err != nil {
		t.Fatal(err)
	}
	status, err = s.HubStatus(ctx)
	if err != nil || !slices.Equal(status.ActiveTasks, ids[1:3]) {
		t.Fatalf("status after release = %+v, %v", status, err)
	}
}

func TestConcurrentClaimsRespectProjectReservation(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "{}")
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

func TestRejectedApprovalEndsTheTaskAsRejected(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, approval := awaitGate(t, s, 1, storage.Gate{Hash: testHash("reject")})
	if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Reject, "not this"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tasks.TaskRejected || got.Reason != "not this" || !got.Status.Terminal() {
		t.Fatalf("rejected task = %+v", got)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim after rejection = %v", err)
	}
	events, err := s.Events(ctx, task.ID, tasks.EventKind(tasks.TaskRejected), tasks.ApprovalRejected)
	if err != nil || len(events) != 2 {
		t.Fatalf("rejection events = %+v, %v", events, err)
	}
}

func TestHandleMarksUnsuccessfulTasksAndRecordsTheNote(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	for _, status := range []tasks.Status{tasks.Failed, tasks.Cancelled, tasks.Interrupted} {
		submitTestTask(t, s, revision)
		task, err := s.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Handle(ctx, task.ID, "too early"); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("handle running task = %v", err)
		}
		if err := s.Finish(ctx, task.ID, task.AttemptID, status, "boom", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
		if err := s.Handle(ctx, task.ID, "fixed by hand"); err != nil {
			t.Fatalf("handle %s: %v", status, err)
		}
		got, err := s.Get(ctx, task.ID)
		if err != nil || !got.Handled() || got.HandledNote != "fixed by hand" || got.Status != status {
			t.Fatalf("handled %s task = %+v, %v", status, got, err)
		}
		events, err := s.Events(ctx, task.ID, tasks.TaskHandled)
		if err != nil || len(events) != 1 || string(events[0].Data) != `{"note":"fixed by hand"}` {
			t.Fatalf("handled events = %+v, %v", events, err)
		}
		listed, err := s.List(ctx)
		if err != nil || !listed[len(listed)-1].Handled() {
			t.Fatalf("list does not expose handled: %+v, %v", listed, err)
		}
		if status == tasks.Interrupted {
			if err := s.Resume(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestHandleRejectsOtherStatesAndBadNotes(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Handle(ctx, task.ID, "note"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("handle succeeded task = %v", err)
	}
	if err := s.Handle(ctx, "t_9999", "note"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("handle missing task = %v", err)
	}
	if _, err := s.Get(ctx, "t_9999"); !errors.Is(err, storage.ErrNotFound) || err.Error() != "task t_9999 does not exist: run goworker list to see the tasks" {
		t.Fatalf("get missing task = %v", err)
	}
	if _, err := s.Approval(ctx, "ap_9999"); !errors.Is(err, storage.ErrNotFound) || err.Error() != "approval ap_9999 does not exist: run goworker approvals list to see the pending ones" {
		t.Fatalf("get missing approval = %v", err)
	}
	if err := s.Cancel(ctx, task.ID); !errors.Is(err, storage.ErrConflict) || err.Error() != "cannot cancel task "+task.ID+" in state succeeded" {
		t.Fatalf("cancel succeeded task = %v", err)
	}
	submitTestTask(t, s, revision)
	failed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, failed.ID, failed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	for _, note := range []string{"", strings.Repeat("x", tasks.MaxHandledNoteBytes+1)} {
		if err := s.Handle(ctx, failed.ID, note); err == nil {
			t.Errorf("note of %d bytes accepted", len(note))
		}
	}
	if err := s.Handle(ctx, failed.ID, strings.Repeat("x", tasks.MaxHandledNoteBytes)); err != nil {
		t.Fatalf("note at the limit: %v", err)
	}
}

func TestAdvanceReworkCountsRoundsAndWritesNothingAtTheLimit(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	advance := func(rework *storage.Rework) error {
		return s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{"step":"x"}`), Rework: rework})
	}
	for range 2 {
		if err := advance(nil); err != nil {
			t.Fatal(err)
		}
	}
	rework := storage.Rework{Target: 0, StepID: "review", TargetID: "implement", MaxRounds: 1, Verdict: "changes", Findings: strings.Repeat("é", 400)}
	for _, tt := range []struct {
		name   string
		rework storage.Rework
	}{
		{"target is the reviewing step", storage.Rework{Target: 2, MaxRounds: 1}},
		{"target is out of range", storage.Rework{Target: -1, MaxRounds: 1}},
		{"no rounds", storage.Rework{Target: 0}},
	} {
		if err := advance(&tt.rework); !errors.Is(err, storage.ErrConflict) || errors.Is(err, storage.ErrReworkLimit) {
			t.Fatalf("%s: error = %v", tt.name, err)
		}
	}
	if err := advance(&rework); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, task.ID)
	if err != nil || got.Step != 0 {
		t.Fatalf("task after rework = %+v, %v; want step 0", got, err)
	}
	for range 2 {
		if err := advance(nil); err != nil {
			t.Fatal(err)
		}
	}
	before := countRows(t, s, `SELECT COUNT(*) FROM events`)
	if err := advance(&rework); !errors.Is(err, storage.ErrReworkLimit) {
		t.Fatalf("spent rounds error = %v", err)
	}
	if after := countRows(t, s, `SELECT COUNT(*) FROM events`); after != before {
		t.Fatalf("a refused round wrote %d events", after-before)
	}
	events, err := s.Events(ctx, task.ID, tasks.ReviewRevise)
	if err != nil || len(events) != 1 || events[0].Step != 2 {
		t.Fatalf("review_revise events = %+v, %v", events, err)
	}
	var data struct {
		Round    int    `json:"round"`
		Findings string `json:"findings"`
	}
	if err := json.Unmarshal(events[0].Data, &data); err != nil || data.Round != 1 || len(data.Findings) > maxMailboxFindingsBytes ||
		!strings.Contains(string(events[0].Data), `"step":"review","target":"implement","round":1,"max_rounds":1,"verdict":"changes"`) {
		t.Fatalf("event data = %s, %v", events[0].Data, err)
	}
}

func TestPassStepsMovesTheCursorWithItsEvents(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	task := claimTestTask(t, s)
	event := func(kind tasks.EventKind, step int) tasks.Event {
		return tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(`{"path":"big"}`)}
	}
	for _, tt := range []struct {
		name   string
		events []tasks.Event
	}{
		{"another step", []tasks.Event{event(tasks.StepDecided, 1)}},
		{"a gap", []tasks.Event{event(tasks.StepDecided, 0), event(tasks.StepSkipped, 2)}},
		{"a step that ran", []tasks.Event{event(tasks.StepDecided, 0), event(tasks.StepCompleted, 1)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := s.PassSteps(ctx, task.ID, task.AttemptID, tt.events); !errors.Is(err, storage.ErrConflict) {
				t.Errorf("%v, want a conflict", err)
			}
		})
	}
	good := []tasks.Event{event(tasks.StepDecided, 0), event(tasks.StepSkipped, 1), event(tasks.StepSkipped, 2)}
	if err := s.PassSteps(ctx, task.ID, "a_9999", good); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("stale attempt: %v, want a conflict", err)
	}
	if err := s.PassSteps(ctx, task.ID, task.AttemptID, good); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, task.ID, tasks.Running); got.Step != 3 || got.AttemptID != task.AttemptID {
		t.Fatalf("task = %+v, want step 3 in the same attempt", got)
	}
	events, err := s.Events(ctx, task.ID, tasks.StepDecided, tasks.StepSkipped, tasks.StepCompleted)
	if err != nil || len(events) != 3 || events[0].Kind != tasks.StepDecided || events[2].Step != 2 {
		t.Fatalf("events = %+v, %v; a refused call must leave none", events, err)
	}
	if err := s.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PassSteps(ctx, task.ID, task.AttemptID, []tasks.Event{event(tasks.StepSkipped, 3)}); !errors.Is(err, storage.ErrCancelRequested) {
		t.Errorf("cancelling task: %v", err)
	}
}

func TestCrashAfterDecisionKeepsAnswer(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	task := claimTestTask(t, s)
	decided := []tasks.Event{{Kind: tasks.StepDecided, Data: json.RawMessage(`{"path":"big"}`)}}
	// The path and the move of the cursor are stored together or not at all.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_move BEFORE UPDATE OF step ON tasks BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PassSteps(ctx, task.ID, task.AttemptID, decided); err == nil {
		t.Fatal("the injected failure was not reported")
	}
	if events, err := s.Events(ctx, task.ID, tasks.StepDecided); err != nil || len(events) != 0 {
		t.Fatalf("events = %+v, %v, want none without the move", events, err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_move"); err != nil {
		t.Fatal(err)
	}
	if err := s.PassSteps(ctx, task.ID, task.AttemptID, decided); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next := openTestStore(t, path)
	if err := next.ResumeOrphans(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if again, err := next.Claim(ctx); err != nil || again.ID != task.ID || again.Step != 1 {
		t.Fatalf("claim after the crash = %+v, %v, want the step after the decision", again, err)
	}
	if events, err := next.Events(ctx, task.ID, tasks.StepDecided); err != nil || len(events) != 1 || string(events[0].Data) != `{"path":"big"}` {
		t.Fatalf("events = %+v, %v, want the path that was taken", events, err)
	}
}

func TestFinishRecordsTheDeliveryThatFollows(t *testing.T) {
	for _, tt := range []struct {
		name   string
		cancel bool
		into   string
		want   string
	}{
		{name: "automatic delivery", into: "work", want: `{"actor":{"kind":"auto"},"into":"work","method":"merge"}`},
		{name: "no delivery"},
		{name: "cancelled", cancel: true, into: "work"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t, ":memory:")
			claimed := claimTestTask(t, s)
			if tt.cancel {
				if err := s.Cancel(t.Context(), claimed.ID); err != nil {
					t.Fatal(err)
				}
			}
			work := tasks.Delivery{Branch: "goworker/" + claimed.ID, Commit: "abc", Into: tt.into, Method: "merge"}
			if err := s.Finish(t.Context(), claimed.ID, claimed.AttemptID, tasks.Succeeded, "", work); err != nil {
				t.Fatal(err)
			}
			events, err := s.Events(t.Context(), claimed.ID, tasks.DeliveryStarted)
			if err != nil {
				t.Fatal(err)
			}
			var data strings.Builder
			for _, event := range events {
				data.Write(event.Data)
			}
			if got := data.String(); got != tt.want {
				t.Errorf("delivery_started = %s, want %s", got, tt.want)
			}
		})
	}
}

// A cancel can arrive while the hub creates the task's branch.
func TestFinishAfterCancelDropsTheDelivery(t *testing.T) {
	s := openTestStore(t, ":memory:")
	claimed := claimTestTask(t, s)
	if err := s.Cancel(t.Context(), claimed.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(t.Context(), claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "goworker/" + claimed.ID, Commit: "abc"}); err != nil {
		t.Fatalf("finish = %v, want the task to end cancelled", err)
	}
	if task := assertStatus(t, s, claimed.ID, tasks.Cancelled); task.Delivery != nil || task.Reason != "cancel_requested" {
		t.Fatalf("task = %+v, want no delivery", task)
	}
}

func TestListPage(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	submit := func(project, inputs string) tasks.Task {
		t.Helper()
		task, err := s.Submit(ctx, revision.ID, storage.Request{
			Workflow: "demo", Project: project, Inputs: json.RawMessage(inputs), Signature: testHash(project + inputs),
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	// t_1..t_5 finish in order; t_6 and t_7 stay queued.
	outcomes := []struct {
		inputs string
		status tasks.Status
	}{
		{`{"n":1}`, tasks.Failed}, {`{"n":2}`, tasks.Succeeded}, {`{ "n": 1 }`, tasks.Failed},
		{`{"n":4}`, tasks.Cancelled}, {`{"n":1}`, tasks.Interrupted},
	}
	var ids []string
	for _, outcome := range outcomes {
		ids = append(ids, submit("p", outcome.inputs).ID)
		claimed, err := s.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Finish(ctx, claimed.ID, claimed.AttemptID, outcome.status, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	ids = append(ids, submit("p", `{"n":6}`).ID, submit("q", `{"n":7}`).ID)

	// t_1 and t_3 have a newer task with the same inputs (t_3 and t_5),
	// whatever their spacing; t_5 has none.
	tests := []struct {
		name           string
		limit          int
		before         string
		want           []int // indexes into ids
		wantNext       int   // index into ids, or -1
		wantSuperseded []int // indexes into ids
	}{
		{"all fit", 200, "", []int{0, 1, 2, 3, 4, 5, 6}, -1, []int{0, 2}},
		{"exactly the finished count", 5, "", []int{0, 1, 2, 3, 4, 5, 6}, -1, []int{0, 2}},
		{"newest finished first", 2, "", []int{3, 4, 5, 6}, 3, nil},
		{"older page", 2, "t_4", []int{1, 2, 5, 6}, 1, []int{2}},
		{"last page", 2, "t_2", []int{0, 5, 6}, -1, []int{0}},
		{"before the oldest", 2, "t_1", []int{5, 6}, -1, nil},
		{"one at a time", 1, "", []int{4, 5, 6}, 4, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := s.ListPage(ctx, tt.limit, tt.before)
			if err != nil {
				t.Fatal(err)
			}
			var got, want, gotSuperseded, wantSuperseded []string
			for _, task := range page.Tasks {
				got = append(got, task.ID)
				if task.Superseded {
					gotSuperseded = append(gotSuperseded, task.ID)
				}
			}
			for _, i := range tt.want {
				want = append(want, ids[i])
			}
			for _, i := range tt.wantSuperseded {
				wantSuperseded = append(wantSuperseded, ids[i])
			}
			wantNext := ""
			if tt.wantNext >= 0 {
				wantNext = ids[tt.wantNext]
			}
			if !slices.Equal(got, want) || page.Next != wantNext {
				t.Fatalf("page = %v next %q, want %v next %q", got, page.Next, want, wantNext)
			}
			if !slices.Equal(gotSuperseded, wantSuperseded) {
				t.Fatalf("superseded = %v, want %v", gotSuperseded, wantSuperseded)
			}
		})
	}

	for _, before := range []string{"nope", "t_x", "ap_1", "t_"} {
		t.Run("malformed before "+before, func(t *testing.T) {
			if _, err := s.ListPage(ctx, 1, before); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("error = %v, want not found", err)
			}
		})
	}
}

// heldStore opens a store at path whose projects a and b take two tasks each
// and submits one task per project, in order.
func heldStore(t *testing.T, path string, projects ...string) (*Store, []tasks.Task) {
	t.Helper()
	s := openTestStore(t, path)
	revision, err := s.Publish(t.Context(), "none", []byte(`{}`), storage.DispatchLimits{MaxSlots: 3, MaxParallel: map[string]int{"a": 2, "b": 2}})
	if err != nil {
		t.Fatal(err)
	}
	submitted := make([]tasks.Task, len(projects))
	for i, project := range projects {
		submitted[i] = submitProjectTask(t, s, revision, project)
	}
	return s, submitted
}

// interruptNext claims want and interrupts it with hold.
func interruptNext(t *testing.T, s *Store, want string, hold storage.Hold) {
	t.Helper()
	task := claimID(t, s, want)
	if err := s.Interrupt(t.Context(), task.ID, task.AttemptID, "cleanup workspace: name already taken", tasks.Delivery{}, hold); err != nil {
		t.Fatal(err)
	}
}

// assertHeld checks that only project is held, by the interrupted tasks want.
func assertHeld(t *testing.T, s *Store, project string, want ...string) {
	t.Helper()
	status, err := s.HubStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if project == "" {
		if len(status.Held) != 0 {
			t.Fatalf("held = %+v, want none", status.Held)
		}
		return
	}
	if len(status.Held) != 1 || status.Held[0].Project != project || !slices.Equal(status.Held[0].Tasks, want) {
		t.Fatalf("held = %+v, want %s by %v", status.Held, project, want)
	}
}

func TestInterruptHoldsByScope(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		hold       storage.Hold
		wantPaused bool
	}{
		{name: "project", hold: storage.HoldProject},
		{name: "all", hold: storage.HoldAll, wantPaused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, submitted := heldStore(t, ":memory:", "a", "a", "b")
			interruptNext(t, s, submitted[0].ID, tt.hold)
			assertHeld(t, s, "a", submitted[0].ID)
			events, err := s.Events(t.Context(), submitted[0].ID, tasks.EventKind(tasks.Interrupted))
			if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"hold":"`+string(tt.hold)+`"`) {
				t.Fatalf("interrupted events = %+v, %v", events, err)
			}
			status, err := s.HubStatus(t.Context())
			if err != nil || status.Paused != tt.wantPaused {
				t.Fatalf("hub status = %+v, %v", status, err)
			}
			if tt.wantPaused {
				if _, err := s.Claim(t.Context()); !errors.Is(err, storage.ErrPaused) {
					t.Fatalf("claim while paused = %v", err)
				}
				return
			}
			// The other project goes on; the older task of the held one waits.
			claimID(t, s, submitted[2].ID)
			if task, err := s.Claim(t.Context()); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("claim in a held project = %+v, %v", task, err)
			}
		})
	}
}

func TestInterruptRefusesAnUnknownHold(t *testing.T) {
	s, submitted := heldStore(t, ":memory:", "a")
	task := claimID(t, s, submitted[0].ID)
	if err := s.Interrupt(t.Context(), task.ID, task.AttemptID, "lost", tasks.Delivery{}, "some"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("interrupt with an unknown hold = %v", err)
	}
	assertStatus(t, s, task.ID, tasks.Running)
}

func TestReconcileReleasesTheHeldProject(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"discard", "keep", "retry"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, submitted := heldStore(t, ":memory:", "a", "a")
			interruptNext(t, s, submitted[0].ID, storage.HoldProject)
			if _, err := s.Reconcile(t.Context(), submitted[0].ID, action, nil); err != nil {
				t.Fatal(err)
			}
			assertHeld(t, s, "")
			claimID(t, s, submitted[1].ID)
			if task, err := s.Get(t.Context(), submitted[0].ID); err != nil || task.HandledNote != "recovered with "+action {
				t.Fatalf("note = %q, %v", task.HandledNote, err)
			}
		})
	}
}

func TestReconcileKeepsTheNoteOfAHandledTask(t *testing.T) {
	t.Parallel()
	s, submitted := heldStore(t, ":memory:", "a")
	id := submitted[0].ID
	interruptNext(t, s, id, storage.HoldProject)
	if err := s.Handle(t.Context(), id, "seen"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(t.Context(), id, "discard", nil); err != nil {
		t.Fatal(err)
	}
	if task, err := s.Get(t.Context(), id); err != nil || task.HandledNote != "seen" {
		t.Fatalf("note = %q, %v", task.HandledNote, err)
	}
}

func TestEveryInterruptedTaskOfAProjectHoldsIt(t *testing.T) {
	s, submitted := heldStore(t, ":memory:", "a", "a", "a")
	first := claimID(t, s, submitted[0].ID)
	second := claimID(t, s, submitted[1].ID)
	for _, task := range []tasks.Task{first, second} {
		if err := s.Interrupt(t.Context(), task.ID, task.AttemptID, "deliver: name already taken", tasks.Delivery{}, storage.HoldProject); err != nil {
			t.Fatal(err)
		}
	}
	assertHeld(t, s, "a", first.ID, second.ID)
	if _, err := s.Reconcile(t.Context(), first.ID, "discard", nil); err != nil {
		t.Fatal(err)
	}
	assertHeld(t, s, "a", second.ID)
	if task, err := s.Claim(t.Context()); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim while one interruption remains = %+v, %v", task, err)
	}
	if _, err := s.Reconcile(t.Context(), second.ID, "keep", nil); err != nil {
		t.Fatal(err)
	}
	claimID(t, s, submitted[2].ID)
}

func TestHeldProjectOutlivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, submitted := heldStore(t, path, "a", "a", "b")
	interruptNext(t, s, submitted[0].ID, storage.HoldProject)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, path)
	if err := reopened.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertHeld(t, reopened, "a", submitted[0].ID)
	claimID(t, reopened, submitted[2].ID)
	if task, err := reopened.Claim(t.Context()); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim in a held project after a restart = %+v, %v", task, err)
	}
}

func TestHubStatusNamesWhoFillsAProject(t *testing.T) {
	t.Parallel()
	s, submitted := heldStore(t, ":memory:", "a", "a", "b", "a", "a", "b")
	assertFull := func(want ...storage.FullProject) {
		t.Helper()
		status, err := s.HubStatus(t.Context())
		if err != nil || status.Full == nil || !slices.EqualFunc(status.Full, want, func(got, want storage.FullProject) bool {
			return got.Project == want.Project && got.MaxParallel == want.MaxParallel && got.Waiting == want.Waiting &&
				slices.Equal(got.Tasks, want.Tasks) && slices.Equal(got.AwaitingApproval, want.AwaitingApproval)
		}) {
			t.Fatalf("full = %+v, %v, want %+v", status.Full, err, want)
		}
	}
	first := claimID(t, s, submitted[0].ID)
	assertFull()

	if err := s.PauseApproval(t.Context(), first.ID, first.AttemptID, storage.Gate{Hash: testHash("h"), Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	second := claimID(t, s, submitted[1].ID)
	claimID(t, s, submitted[2].ID)
	// Project b has a place left, so its queued task waits for nothing in it.
	assertFull(storage.FullProject{Project: "a", MaxParallel: 2, Waiting: 2, Tasks: []string{first.ID, second.ID}, AwaitingApproval: []string{first.ID}})

	// A task that waits for an answer gives its place up. Once answered it waits for one.
	if err := s.PauseQuestion(t.Context(), second.ID, second.AttemptID, "", json.RawMessage(`{"number":1}`)); err != nil {
		t.Fatal(err)
	}
	assertFull()
	third := claimID(t, s, submitted[3].ID)
	if err := s.AnswerQuestion(t.Context(), second.ID, 1, json.RawMessage(`{"number":1}`)); err != nil {
		t.Fatal(err)
	}
	assertFull(storage.FullProject{Project: "a", MaxParallel: 2, Waiting: 2, Tasks: []string{first.ID, third.ID}, AwaitingApproval: []string{first.ID}})
}
