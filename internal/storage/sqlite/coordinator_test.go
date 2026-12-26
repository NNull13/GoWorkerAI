package sqlite

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func submitChild(t *testing.T, s *Store, revision tasks.Revision, parent tasks.Task, label string) tasks.Task {
	t.Helper()
	child, err := s.Submit(t.Context(), revision.ID, storage.Request{
		Workflow: "child", Project: parent.Project, Signature: testHash(label), Key: "child/" + parent.ID + "/" + label,
		Inputs: json.RawMessage(`{"board_id":"B-` + label + `"}`), Source: "agent", ParentTaskID: parent.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func mailboxEntries(t *testing.T, s *Store, id string) []mailboxEntry {
	t.Helper()
	events, err := s.Events(t.Context(), id, tasks.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	var out []mailboxEntry
	for _, event := range events {
		var entry mailboxEntry
		if err := json.Unmarshal(event.Data, &entry); err != nil {
			t.Fatal(err)
		}
		out = append(out, entry)
	}
	return out
}

func claimID(t *testing.T, s *Store, want string) tasks.Task {
	t.Helper()
	task, err := s.Claim(t.Context())
	if err != nil || task.ID != want {
		t.Fatalf("claim = %+v, %v, want %s", task, err, want)
	}
	return task
}

func TestParkedCoordinatorReleasesTheProjectAndCollectsMailbox(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	s := openTestStore(t, path)
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first, second := submitChild(t, s, revision, parent, "one"), submitChild(t, s, revision, parent, "two")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait","notes":"plan"}`)); err != nil {
		t.Fatal(err)
	}
	parked := assertStatus(t, s, parent.ID, tasks.Waiting)
	if parked.AttemptID != "" || parked.Step != 0 {
		t.Fatalf("parked = %+v", parked)
	}
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{}`)); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second park = %v", err)
	}

	// The coordinator holds no project reservation, so its first child runs.
	child := claimID(t, s, first.ID)
	evidence, _ := json.Marshal(workflows.StepEvidence{Step: "review", Handoff: true,
		Output: `{"verdict":"approve","findings":"` + strings.Repeat("f", 700) + `"}`})
	if err := s.Advance(ctx, child.ID, child.AttemptID, storage.StepCompletion{Evidence: evidence}); err != nil {
		t.Fatal(err)
	}
	hash := testHash("gate")
	if err := s.PauseApproval(ctx, child.ID, child.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	approval, err := pendingApproval(ctx, s.readDB, child.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, approval.ID, hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	child = claimID(t, s, first.ID)
	if err := s.Finish(ctx, child.ID, child.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "goworker/" + child.ID, Commit: "abc"}); err != nil {
		t.Fatal(err)
	}
	entries := mailboxEntries(t, s, parent.ID)
	if len(entries) != 3 || entries[0].Kind != workflows.MailboxApprovalRequested ||
		entries[1].Kind != workflows.MailboxApprovalDecided || entries[1].Decision != "approved" ||
		entries[2].Kind != workflows.MailboxChildFinished || entries[2].Status != "succeeded" {
		t.Fatalf("mailbox = %+v", entries)
	}
	last := entries[2]
	if last.Child != first.ID || last.Workflow != "child" || last.BoardID != "B-one" || last.Verdict != "approve" ||
		len(last.Findings) > maxMailboxFindingsBytes || !strings.HasSuffix(last.Findings, "…") || last.Delivery != "goworker/"+first.ID {
		t.Fatalf("finished entry = %+v", last)
	}

	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].ID != parent.ID || len(waiting[0].Mailbox) != 3 ||
		waiting[0].OpenChildren != 1 || waiting[0].Wakes != 0 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	through := waiting[0].Mailbox[2].Seq
	if err := s.Wake(ctx, parent.ID, through, 1); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, parent.ID, tasks.Ready)
	run = claimID(t, s, parent.ID)
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}

	// A restart keeps the coordinator waiting with its mailbox.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, parent.ID, tasks.Waiting)
	child = claimID(t, s, second.ID)
	if err := s.Finish(ctx, child.ID, child.AttemptID, tasks.Failed, "check_failed_out_of_scope: step check", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	waiting, err = s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 1 || waiting[0].Mailbox[0].Kind != workflows.MailboxOutOfScope ||
		waiting[0].Wakes != 1 || waiting[0].OpenChildren != 0 {
		t.Fatalf("waiting after restart = %+v, %v", waiting, err)
	}

	// The wake budget is durable: a spent budget keeps the task waiting for a human.
	for range 2 {
		if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[0].Seq, 1); !errors.Is(err, storage.ErrWakeLimit) {
			t.Fatalf("wake over budget = %v", err)
		}
	}
	spent := assertStatus(t, s, parent.ID, tasks.Waiting)
	if spent.Reason != storage.WakeBudgetSpent {
		t.Fatalf("spent = %+v", spent)
	}
	if events, err := s.Events(ctx, parent.ID, tasks.CoordinatorBudgetSpent); err != nil || len(events) != 1 {
		t.Fatalf("budget events = %+v, %v", events, err)
	}
	if err := s.Cancel(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, parent.ID, tasks.Cancelled)
	if err := s.Wake(ctx, parent.ID, 0, 5); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("wake a cancelled task = %v", err)
	}
}

func TestEndWaitingAndMailboxOfFinishedParents(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	child := submitChild(t, s, revision, parent, "one")
	if err := s.EndWaiting(ctx, parent.ID, tasks.Succeeded, "", tasks.Delivery{}, storage.HoldAll); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("end a running task = %v", err)
	}
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`not json`)); err == nil {
		t.Fatal("park accepted an invalid handoff")
	}
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	// A successful child that reports out-of-scope work posts out_of_scope.
	reporter := submitChild(t, s, revision, parent, "two")
	claimed := claimID(t, s, child.ID)
	if err := s.Cancel(ctx, claimed.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Cancelled, "cancel_requested", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	claimed = claimID(t, s, reporter.ID)
	evidence, _ := json.Marshal(workflows.StepEvidence{Step: "implement", Handoff: true, Output: `{"out_of_scope":"needs a schema change"}`})
	if err := s.Advance(ctx, claimed.ID, claimed.AttemptID, storage.StepCompletion{Evidence: evidence}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	entries := mailboxEntries(t, s, parent.ID)
	if len(entries) != 2 || entries[0].Kind != workflows.MailboxChildFinished || entries[0].Status != "cancelled" ||
		entries[1].Kind != workflows.MailboxOutOfScope || entries[1].OutOfScope != "needs a schema change" {
		t.Fatalf("mailbox = %+v", entries)
	}
	child = submitChild(t, s, revision, parent, "three")
	if err := s.EndWaiting(ctx, parent.ID, tasks.Ready, "", tasks.Delivery{}, storage.HoldAll); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("end as ready = %v", err)
	}
	if err := s.EndWaiting(ctx, parent.ID, tasks.Failed, "workspace_lost", tasks.Delivery{}, storage.HoldAll); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, parent.ID, tasks.Failed); got.Reason != "workspace_lost" {
		t.Fatalf("ended = %+v", got)
	}
	// A finished parent gets no mailbox entries.
	if err := s.Cancel(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	if entries := mailboxEntries(t, s, parent.ID); len(entries) != 2 {
		t.Fatalf("mailbox of a finished parent = %+v", entries)
	}
}

func TestParkHonorsCancellation(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	if err := s.Cancel(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{}`)); !errors.Is(err, storage.ErrCancelRequested) {
		t.Fatalf("park while cancelling = %v", err)
	}
}

func TestTerminalMailboxKind(t *testing.T) {
	for _, tt := range []struct {
		status tasks.Status
		reason string
		want   string
	}{
		{tasks.Succeeded, "", workflows.MailboxChildFinished},
		{tasks.Cancelled, "cancel_requested", workflows.MailboxChildFinished},
		{tasks.Failed, "boom", workflows.MailboxChildFailed},
		{tasks.Interrupted, "orphaned_attempt", workflows.MailboxChildFailed},
		{tasks.TaskRejected, "not needed", workflows.MailboxChildFailed},
		{tasks.Failed, "check_failed_out_of_scope: step c", workflows.MailboxOutOfScope},
	} {
		if got := terminalMailboxKind(tt.status, tt.reason); got != tt.want {
			t.Errorf("terminalMailboxKind(%s, %q) = %s, want %s", tt.status, tt.reason, got, tt.want)
		}
	}
	if got := clipUTF8("ééé", 4); got != "…" {
		t.Fatalf("clip = %q", got)
	}
}

func TestMailboxGoesOnlyToWaitingOrWakeStepParents(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	if _, err := s.Publish(ctx, revision.ID, []byte("{}"), storage.DispatchLimits{MaxSlots: 2, MaxParallel: map[string]int{"repo": 3}}); err != nil {
		t.Fatal(err)
	}
	parent := submitProjectTask(t, s, revision, "repo")
	claimID(t, s, parent.ID)
	plain := submitChild(t, s, revision, parent, "plain")
	flagged, err := s.Submit(ctx, revision.ID, storage.Request{
		Workflow: "child", Project: parent.Project, Signature: testHash("flagged"), Key: "child/" + parent.ID + "/flagged",
		Source: "agent", ParentTaskID: parent.ID, Mailbox: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, child := range []tasks.Task{plain, flagged} {
		run := claimID(t, s, child.ID)
		if err := s.Finish(ctx, run.ID, run.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	// The running parent is no wake step for its plain child, so only the flagged child posts.
	if entries := mailboxEntries(t, s, parent.ID); len(entries) != 1 || entries[0].Child != flagged.ID {
		t.Fatalf("mailbox of a running parent = %+v", entries)
	}
}

func TestWakeWaitsForAFreeProjectReservation(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	limits := storage.DispatchLimits{MaxSlots: 2}
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	child := submitChild(t, s, revision, parent, "one")
	sibling := submitChild(t, s, revision, parent, "two")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	failed := claimID(t, s, child.ID)
	if err := s.Finish(ctx, failed.ID, failed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	running := claimID(t, s, sibling.ID)
	queued := submitChild(t, s, revision, parent, "three")
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 1 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	// The running sibling holds the project's only reservation: the wake waits.
	if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[0].Seq, 3); !errors.Is(err, storage.ErrWakeDeferred) {
		t.Fatalf("wake into a full project = %v", err)
	}
	assertStatus(t, s, parent.ID, tasks.Waiting)
	if events, err := s.Events(ctx, parent.ID, tasks.CoordinatorWoken); err != nil || len(events) != 0 {
		t.Fatalf("deferred wake events = %+v, %v", events, err)
	}
	active, err := s.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, active.ID, []byte(`{"next":1}`), limits); err != nil {
		t.Fatalf("publish while a wake is deferred: %v", err)
	}
	// The due wake reserves the next free place: the queued child waits behind it.
	if got := assertStatus(t, s, parent.ID, tasks.Waiting); got.Reason != storage.WakeDue {
		t.Fatalf("deferred coordinator = %+v", got)
	}
	if err := s.Finish(ctx, running.ID, running.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if task, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim behind a due wake = %+v, %v", task, err)
	}
	waiting, err = s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 2 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[1].Seq, 3); err != nil {
		t.Fatal(err)
	}
	if got := assertStatus(t, s, parent.ID, tasks.Ready); got.Reason != "" {
		t.Fatalf("woken coordinator = %+v", got)
	}
	claimID(t, s, parent.ID)
	assertStatus(t, s, queued.ID, tasks.Queued)
}

func TestChildWaitingForAPathDoesNotHoldTheWake(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	failing := submitChild(t, s, revision, parent, "one")
	deciding := submitChild(t, s, revision, parent, "two")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	finishChild(t, s, failing.ID, tasks.Failed)
	child := claimID(t, s, deciding.ID)
	if err := s.PauseDecision(ctx, child.ID, child.AttemptID, "", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 1 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[0].Seq, 3); err != nil {
		t.Fatalf("wake while a child waits for a person: %v", err)
	}
}

func TestEndWaitingRefusesAnIdleEndWithNews(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	if _, err := s.Publish(ctx, revision.ID, []byte("{}"), storage.DispatchLimits{MaxSlots: 2, MaxParallel: map[string]int{"repo": 2}}); err != nil {
		t.Fatal(err)
	}
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	child := submitChild(t, s, revision, parent, "one")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.EndWaiting(ctx, parent.ID, tasks.Succeeded, "", tasks.Delivery{}, storage.HoldAll); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("idle end with an open child = %v", err)
	}
	claimed := claimID(t, s, child.ID)
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := s.EndWaiting(ctx, parent.ID, tasks.Succeeded, "", tasks.Delivery{}, storage.HoldAll); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("idle end with an unread mailbox entry = %v", err)
	}
	assertStatus(t, s, parent.ID, tasks.Waiting)
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 1 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[0].Seq, 3); err != nil {
		t.Fatal(err)
	}
	rerun := claimID(t, s, parent.ID)
	if err := s.Park(ctx, parent.ID, rerun.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.EndWaiting(ctx, parent.ID, tasks.Succeeded, "", tasks.Delivery{}, storage.HoldAll); err != nil {
		t.Fatalf("idle end after the mailbox was read = %v", err)
	}
	assertStatus(t, s, parent.ID, tasks.Succeeded)
}

func TestMailboxRoundIsBoundedByTheWakes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	if _, err := s.Publish(ctx, revision.ID, []byte("{}"), storage.DispatchLimits{MaxSlots: 2, MaxParallel: map[string]int{"repo": 3}}); err != nil {
		t.Fatal(err)
	}
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first := submitChild(t, s, revision, parent, "one")
	second := submitChild(t, s, revision, parent, "two")
	third := submitChild(t, s, revision, parent, "three")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	for _, child := range []tasks.Task{first, second} {
		claimed := claimID(t, s, child.ID)
		if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := s.Events(ctx, parent.ID, tasks.Mailbox)
	if err != nil || len(events) != 2 {
		t.Fatalf("mailbox = %+v, %v", events, err)
	}
	// A later entry outside the window is not read.
	if err := s.Cancel(ctx, third.ID); err != nil {
		t.Fatal(err)
	}
	round, err := s.MailboxRound(ctx, parent.ID, events[0].Seq, events[1].Seq)
	if err != nil {
		t.Fatal(err)
	}
	var window mailboxEntry
	if len(round.Events) != 1 || json.Unmarshal(round.Events[0], &window) != nil || window.Child != second.ID {
		t.Fatalf("round events = %s", round.Events)
	}
	if len(round.Latest) != 2 {
		t.Fatalf("round latest = %s", round.Latest)
	}
	for i, want := range []string{first.ID, second.ID} {
		var entry mailboxEntry
		if json.Unmarshal(round.Latest[i], &entry) != nil || entry.Child != want {
			t.Fatalf("latest[%d] = %s, want %s", i, round.Latest[i], want)
		}
	}
}

func TestCancelledChildPostsChildFinished(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	queued := submitChild(t, s, revision, parent, "queued")
	running := submitChild(t, s, revision, parent, "running")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, queued.ID); err != nil {
		t.Fatal(err)
	}
	claimed := claimID(t, s, running.ID)
	if err := s.Cancel(ctx, claimed.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Cancelled, "cancel_requested", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	entries := mailboxEntries(t, s, parent.ID)
	if len(entries) != 2 {
		t.Fatalf("mailbox = %+v", entries)
	}
	for i, want := range []string{queued.ID, running.ID} {
		if entry := entries[i]; entry.Child != want || entry.Kind != workflows.MailboxChildFinished || entry.Status != "cancelled" {
			t.Fatalf("entry %d = %+v, want child_finished for cancelled %s", i, entry, want)
		}
	}
}

func TestRejectedChildIsFinishedAndFailed(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first := submitChild(t, s, revision, parent, "one")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	child := claimID(t, s, first.ID)
	hash := testHash("gate")
	if err := s.PauseApproval(ctx, child.ID, child.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	approval, err := pendingApproval(ctx, s.readDB, child.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, approval.ID, hash, tasks.Reject, "not needed"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, first.ID, tasks.TaskRejected)
	entries := mailboxEntries(t, s, parent.ID)
	if last := entries[len(entries)-1]; last.Kind != workflows.MailboxChildFailed || last.Status != "rejected" {
		t.Fatalf("mailbox = %+v", entries)
	}
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].OpenChildren != 0 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
}

func TestMilestoneQueriesUseTheMilestoneIndex(t *testing.T) {
	t.Parallel()
	s := openTestStore(t, filepath.Join(t.TempDir(), "hub.db"))
	tests := []struct {
		name  string
		query string
		args  []any
	}{
		{"mailbox counts", mailboxCountsQuery, []any{1, tasks.CoordinatorWoken, 0}},
		{"unread mailbox", mailboxUnreadQuery, []any{1, tasks.Mailbox, 0}},
		{"mailbox round events", mailboxRoundEventsQuery, []any{1, tasks.Mailbox, 0, 10}},
		{"mailbox round latest", mailboxRoundLatestQuery, []any{1, tasks.Mailbox, 10}},
		{"wake count", wakeCountQuery, []any{1, tasks.CoordinatorWoken, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := s.readDB.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tt.query, tt.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan strings.Builder
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan.WriteString(detail + "\n")
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan.String(), "events_milestones") || strings.Contains(plan.String(), "events_task") {
				t.Errorf("plan does not use events_milestones only:\n%s", plan.String())
			}
		})
	}
}

// finishChild claims a child, which must be the next queued task, and ends it.
func finishChild(t *testing.T, s *Store, id string, status tasks.Status) {
	t.Helper()
	child := claimID(t, s, id)
	if err := s.Finish(t.Context(), child.ID, child.AttemptID, status, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
}

func TestChildrenThatEndTogetherAreConsumedByTheirOwnWakes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first, second := submitChild(t, s, revision, parent, "one"), submitChild(t, s, revision, parent, "two")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	finishChild(t, s, first.ID, tasks.Succeeded)
	// The hub reads the mailbox here; the second child ends before it wakes the coordinator.
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || len(waiting[0].Mailbox) != 1 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	finishChild(t, s, second.ID, tasks.Succeeded)
	if err := s.Wake(ctx, parent.ID, waiting[0].Mailbox[0].Seq, 3); err != nil {
		t.Fatal(err)
	}
	run = claimID(t, s, parent.ID)
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	waiting, err = s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].OpenChildren != 0 || len(waiting[0].Mailbox) != 1 {
		t.Fatalf("waiting after the first wake = %+v, %v", waiting, err)
	}
	if entry := mailboxEntries(t, s, parent.ID)[1]; entry.Child != second.ID {
		t.Fatalf("unread entry = %+v, want the one of %s", entry, second.ID)
	}
	round, err := s.MailboxRound(ctx, parent.ID, 0, waiting[0].Mailbox[0].Seq)
	if err != nil || len(round.Events) != 2 || len(round.Latest) != 2 {
		t.Fatalf("round = %+v, %v", round, err)
	}
}

func TestChildCancelledAtItsApprovalPostsOneFinishedEntry(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first := submitChild(t, s, revision, parent, "one")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	child := claimID(t, s, first.ID)
	gate := storage.Gate{Hash: testHash("gate"), Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}
	if err := s.PauseApproval(ctx, child.ID, child.AttemptID, gate); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, first.ID, tasks.Cancelled)
	var kinds []string
	for _, entry := range mailboxEntries(t, s, parent.ID) {
		kinds = append(kinds, entry.Kind+"/"+entry.Status)
	}
	if want := []string{workflows.MailboxApprovalRequested + "/awaiting_approval", workflows.MailboxChildFinished + "/cancelled"}; strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("mailbox = %v, want %v", kinds, want)
	}
	waiting, err := s.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].OpenChildren != 0 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
}

func TestCancelledCoordinatorIgnoresItsChildAtTheApproval(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	run := claimID(t, s, parent.ID)
	first := submitChild(t, s, revision, parent, "one")
	if err := s.Park(ctx, parent.ID, run.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	child := claimID(t, s, first.ID)
	hash := testHash("gate")
	if err := s.PauseApproval(ctx, child.ID, child.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	approval, err := pendingApproval(ctx, s.readDB, child.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, approval.ID, hash, tasks.Reject, "the coordinator is gone"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s, first.ID, tasks.TaskRejected)
	if entries := mailboxEntries(t, s, parent.ID); len(entries) != 1 || entries[0].Kind != workflows.MailboxApprovalRequested {
		t.Fatalf("mailbox of the cancelled coordinator = %+v, want only the entry from before the cancel", entries)
	}
	if waiting, err := s.DueWakes(ctx); err != nil || len(waiting) != 0 {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
}

func TestWorkflowWakeKeepsCoordinatorMailAndDefersToProject(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	running := claimID(t, s, parent.ID)
	agentChild := submitChild(t, s, revision, parent, "agent")
	child, err := s.Submit(ctx, revision.ID, storage.Request{Workflow: "child", Project: "repo", Source: tasks.SourceWorkflow, ParentTaskID: parent.ID, ParentAttempt: running.AttemptID, WaitForChild: true, Signature: testHash("workflow send")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ParkSend(ctx, parent.ID, running.AttemptID, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	finishChild(t, s, agentChild.ID, tasks.Succeeded)
	claimed := claimID(t, s, child.ID)
	if err := s.WakeSend(ctx, parent.ID); !errors.Is(err, storage.ErrWakeDeferred) {
		t.Fatalf("wake in full project = %v", err)
	}
	waiting := assertStatus(t, s, parent.ID, tasks.Waiting)
	if !strings.Contains(waiting.Reason, child.ID) {
		t.Fatalf("waiting reason = %q", waiting.Reason)
	}
	queued := submitProjectTask(t, s, revision, "repo")
	if err := s.Finish(ctx, child.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim ahead of a due send = %v", err)
	}
	if err := s.WakeSend(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	resumed := claimID(t, s, parent.ID)
	if err := s.Park(ctx, parent.ID, resumed.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	due, err := s.DueWakes(ctx)
	if err != nil || len(due) != 1 || due[0].Wakes != 0 || len(due[0].Mailbox) != 1 {
		t.Fatalf("mailbox = %+v, %v", due, err)
	}
	if entries := mailboxEntries(t, s, parent.ID); len(entries) != 1 || entries[0].Child != agentChild.ID {
		t.Fatalf("mailbox entries = %+v", entries)
	}
	assertStatus(t, s, queued.ID, tasks.Queued)
}

// A step sent a task without waiting for it, and then the coordinator of the
// same task asks for it.
func TestCoordinatorWaitsForASentTaskItAsksFor(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	parent := submitProjectTask(t, s, revision, "repo")
	running := claimID(t, s, parent.ID)
	send := storage.Request{Workflow: "child", Project: "other", Source: tasks.SourceWorkflow, ParentTaskID: parent.ID, ParentAttempt: running.AttemptID,
		Key: "child/" + parent.ID + "/shared", Signature: testHash("shared")}
	child, err := s.Submit(ctx, revision.ID, send)
	if err != nil {
		t.Fatal(err)
	}
	open := func() int {
		t.Helper()
		due, err := s.DueWakes(ctx)
		if err != nil || len(due) != 1 {
			t.Fatalf("waiting tasks = %+v, %v", due, err)
		}
		return due[0].OpenChildren
	}
	if err := s.Park(ctx, parent.ID, running.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	if got := open(); got != 0 {
		t.Fatalf("open children = %d before the coordinator asks, want none", got)
	}
	ask := storage.Request{Workflow: "child", Project: "other", Source: "agent", ParentTaskID: parent.ID, Mailbox: true, Key: send.Key, Signature: send.Signature}
	if again, err := s.Submit(ctx, revision.ID, ask); err != nil || again.ID != child.ID {
		t.Fatalf("asked for %+v, %v, want %s", again, err, child.ID)
	}
	if got := open(); got != 1 {
		t.Fatalf("open children = %d after the coordinator asks, want 1", got)
	}
	finishChild(t, s, child.ID, tasks.Succeeded)
	if entries := mailboxEntries(t, s, parent.ID); len(entries) != 1 || entries[0].Child != child.ID {
		t.Fatalf("mailbox = %+v, want the end of %s", entries, child.ID)
	}
}
