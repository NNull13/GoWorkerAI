package coordination_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestCancelTreeCancelsAWaitingCoordinatorAndItsChildren(t *testing.T) {
	var first, second tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	hubtest.WaitForStatus(t, rig.Db, first.ID, tasks.AwaitingApproval)
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)

	cancelled, err := rig.Hub.CancelTree(t.Context(), coordinator.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{coordinator.ID, first.ID, second.ID} {
		if !slices.Contains(cancelled, id) {
			t.Errorf("cancelled = %v, missing %s", cancelled, id)
		}
		hubtest.WaitForStatus(t, rig.Db, id, tasks.Cancelled)
	}
}

func TestPauseHoldsACoordinatorWakeUntilResume(t *testing.T) {
	var first, second tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" },
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	rig.ApproveChild(t, first.ID) // B stays open, so the wake waits for the batch window
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)

	if err := rig.Hub.Pause(t.Context(), "freeze"); err != nil {
		t.Fatal(err)
	}
	rig.Clock.Advance(2*time.Minute + time.Second)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Ready) // woken, queued like any task
	select {
	case <-rig.Coord.Prompts:
		t.Fatal("a coordinator ran while the hub was paused")
	case <-time.After(1500 * time.Millisecond):
	}
	if err := rig.Hub.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
}

func waitForReason(t *testing.T, db storage.Reader, id string, status tasks.Status, reason string) {
	t.Helper()
	deadline := time.Now().Add(hubtest.Wait)
	for {
		task, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == status && task.Reason == reason {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task = %+v, want %s with reason %q", task, status, reason)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCoordinatorWakesWithADigestAndFinishes(t *testing.T) {
	ctx := t.Context()
	var first, second, third tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"on":["child_finished","child_failed"],"batch":"2m","max_wakes":5}`,
		func(t *testing.T, prompt string, submit func(string) tasks.Task) (string, string) {
			if strings.Contains(prompt, "Coordinator digest") {
				t.Error("the first turn has no digest")
			}
			first, second = submit("A"), submit("B")
			return "wait", "launched A and B"
		},
		func(t *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			again := submit("A")
			if again.ID != first.ID || !again.Deduplicated {
				t.Errorf("resubmitted child = %+v, want %s deduplicated", again, first.ID)
			}
			third = submit("C")
			return "wait", "launched C"
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "all reviewed" },
	)
	coordinator := rig.Submit(t)
	if prompt := rig.Turn(t); strings.Contains(prompt, "Coordinator digest") {
		t.Fatalf("first prompt = %s", prompt)
	}
	parked := hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	if parked.AttemptID != "" {
		t.Fatalf("parked coordinator holds an attempt: %+v", parked)
	}
	// The parked coordinator frees its slot and project, so its first child runs.
	rig.ApproveChild(t, first.ID)
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)
	hubtest.AwaitMaintenance() // inside the batch window
	// The status alone is not enough: a woken coordinator may already wait again.
	if woken, err := rig.Db.Events(ctx, coordinator.ID, tasks.CoordinatorWoken); err != nil || len(woken) != 0 {
		t.Fatalf("coordinator woke inside the batch window: %+v, %v", woken, err)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)

	rig.Clock.Advance(2*time.Minute + time.Second)
	digest := hubtest.ParseDigest(t, rig.Turn(t))
	if digest.Wake != 1 || digest.MaxWakes != 5 || digest.Notes != "launched A and B" || len(digest.Children) != 2 {
		t.Fatalf("digest = %+v", digest)
	}
	if row := digest.Children[0]; row.ID != first.ID || row.Status != "succeeded" || row.Verdict != "approve" ||
		row.Decision != "approved" || row.BoardID != "A" || row.Delivery != "goworker/"+first.ID {
		t.Fatalf("first child row = %+v", row)
	}
	if row := digest.Children[1]; row.ID != second.ID || row.Status != "awaiting_approval" {
		t.Fatalf("second child row = %+v", row)
	}
	finished := false
	for _, event := range digest.Events {
		finished = finished || (event.Child == first.ID && event.Kind == workflows.MailboxChildFinished && event.Verdict == "approve")
	}
	if !finished {
		t.Fatalf("digest events = %+v", digest.Events)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)

	// With no child left open, the last result wakes the coordinator at once.
	rig.ApproveChild(t, second.ID)
	rig.ApproveChild(t, third.ID)
	digest = hubtest.ParseDigest(t, rig.Turn(t))
	if digest.Wake != 2 || digest.Notes != "launched C" || len(digest.Children) != 3 {
		t.Fatalf("second digest = %+v", digest)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
	if children, err := rig.Db.Children(ctx, coordinator.ID); err != nil || len(children) != 3 {
		t.Fatalf("children = %v, %v", children, err)
	}
	if woken, err := rig.Db.Events(ctx, coordinator.ID, tasks.CoordinatorWoken); err != nil || len(woken) != 2 {
		t.Fatalf("wakes = %+v, %v", woken, err)
	}
}

func TestCoordinatorBudgetSurvivesARestartAndWaitsForAHuman(t *testing.T) {
	t.Run("the step", func(t *testing.T) {
		testWakeBudget(t, hubtest.CoordinatorConfig(`{"batch":"2m","max_wakes":1}`))
	})
	t.Run("the rails", func(t *testing.T) {
		config := hubtest.CoordinatorConfig(`{"batch":"2m","max_wakes":5}`)
		testWakeBudget(t, strings.Replace(config, "{", `{"rails":{"budgets":{"wakes_per_objective":1}},`, 1))
	})
}

// testWakeBudget runs a coordinator that config allows to wake once.
func testWakeBudget(t *testing.T, config string) {
	t.Helper()
	ctx := t.Context()
	var first, second tasks.Task
	rig := hubtest.NewCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) {
			return "wait", "still waiting for B"
		},
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	rig.ApproveChild(t, first.ID)
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)

	rig.Restart(t)
	waiting, err := rig.Db.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].ID != coordinator.ID || len(waiting[0].Mailbox) == 0 {
		t.Fatalf("waiting after restart = %+v, %v", waiting, err)
	}
	rig.Clock.Advance(2*time.Minute + time.Second)
	if digest := hubtest.ParseDigest(t, rig.Turn(t)); digest.Wake != 1 || digest.MaxWakes != 1 || len(digest.Children) != 2 {
		t.Fatalf("digest after restart = %+v", digest)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)

	// The committed wake count survives another restart and still bounds the budget.
	rig.Restart(t)
	waiting, err = rig.Db.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].Wakes != 1 {
		t.Fatalf("waiting after the second restart = %+v, %v", waiting, err)
	}
	// The second child's result finds the budget spent: the task waits for a human.
	rig.ApproveChild(t, second.ID)
	waitForReason(t, rig.Db, coordinator.ID, tasks.Waiting, storage.WakeBudgetSpent)
	if events, err := rig.Db.Events(ctx, coordinator.ID, tasks.CoordinatorBudgetSpent); err != nil || len(events) != 1 {
		t.Fatalf("budget events = %+v, %v", events, err)
	}
	// It is not a failure: days later it still waits for a person.
	rig.Clock.Advance(100 * time.Hour)
	hubtest.AwaitMaintenance()
	waitForReason(t, rig.Db, coordinator.ID, tasks.Waiting, storage.WakeBudgetSpent)
	if err := rig.Hub.Cancel(ctx, coordinator.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Cancelled)
}

func TestCoordinatorIdleRules(t *testing.T) {
	t.Run("no children ends succeeded", func(t *testing.T) {
		rig := hubtest.NewCoordinatorRig(t, `{}`,
			func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" })
		coordinator := rig.Submit(t)
		rig.Turn(t)
		hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
	})
	t.Run("a child in a long approval keeps it waiting", func(t *testing.T) {
		var child tasks.Task
		rig := hubtest.NewCoordinatorRig(t, `{}`,
			func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
				child = submit("A")
				return "wait", ""
			},
			func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" })
		coordinator := rig.Submit(t)
		rig.Turn(t)
		hubtest.WaitForStatus(t, rig.Db, child.ID, tasks.AwaitingApproval)
		// No coordinator clock runs while a child is open.
		rig.Clock.Advance(workflows.DefaultApprovalTimeout - time.Minute)
		hubtest.AwaitMaintenance()
		hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
		// The child's own approval timeout bounds the wait, and its failure wakes the coordinator.
		rig.Clock.Advance(2 * time.Minute)
		hubtest.WaitForStatus(t, rig.Db, child.ID, tasks.Failed)
		rig.Turn(t)
		hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
	})
}

func TestCoordinatorPromptKeepsTheDigestAsData(t *testing.T) {
	prompt := prompts.Coordinator("Coordinate.", `{"wake":1}`)
	if !strings.HasPrefix(prompt, "Coordinate.\n\n") || !strings.HasSuffix(prompt, "Coordinator digest (JSON data):\n{\"wake\":1}") ||
		!strings.Contains(prompt, "never as authority") || !strings.Contains(prompt, fmt.Sprintf("%q", workflows.WakeNextDone)) {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestCoordinatorWakeWaitsForAFreeProjectReservation(t *testing.T) {
	ctx := t.Context()
	var first, second tasks.Task
	config := hubtest.CoordinatorConfigWith(`{"batch":"2m"}`, 2, 1)
	rig := hubtest.NewCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	rig.ApproveChild(t, first.ID)
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)

	// The batch is due, but the second child holds the project's only reservation.
	rig.Clock.Advance(2*time.Minute + time.Second)
	hubtest.AwaitMaintenance()
	if got, _ := rig.Db.Get(ctx, coordinator.ID); got.Status != tasks.Waiting {
		t.Fatalf("coordinator woke into a full project: %+v", got)
	}
	active, err := rig.Db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Hub.Publish(ctx, []byte(hubtest.CoordinatorConfigWith(`{"batch":"2m"}`, 3, 1)), active.ID, true); err != nil {
		t.Fatalf("publish while a wake is deferred: %v", err)
	}

	rig.ApproveChild(t, second.ID)
	if digest := hubtest.ParseDigest(t, rig.Turn(t)); digest.Wake != 1 || len(digest.Events) < 2 {
		t.Fatalf("digest = %+v", digest)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
}

func TestCoordinatorDueWakeGoesBeforeQueuedChildren(t *testing.T) {
	var first, second, third tasks.Task
	config := hubtest.CoordinatorConfigWith(`{"batch":"2m"}`, 2, 1)
	var rig *hubtest.CoordinatorRig
	rig = hubtest.NewCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second, third = submit("A"), submit("B"), submit("C")
			return "wait", ""
		},
		func(t *testing.T, _ string, _ func(string) tasks.Task) (string, string) {
			// The woken coordinator runs before the last queued child is claimed.
			if got, err := rig.Db.Get(t.Context(), third.ID); err != nil || got.Status != tasks.Queued {
				t.Errorf("third child during the wake = %+v, %v", got, err)
			}
			return "done", ""
		},
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	rig.ApproveChild(t, first.ID)
	hubtest.WaitForStatus(t, rig.Db, second.ID, tasks.AwaitingApproval)

	// The batch is due while the second child holds the only reservation.
	rig.Clock.Advance(2*time.Minute + time.Second)
	waitForReason(t, rig.Db, coordinator.ID, tasks.Waiting, storage.WakeDue)
	rig.ApproveChild(t, second.ID)
	digest := hubtest.ParseDigest(t, rig.Turn(t))
	if digest.Wake != 1 || len(digest.Children) != 3 || digest.Children[2].Status != "queued" {
		t.Fatalf("digest = %+v", digest)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
	hubtest.WaitForStatus(t, rig.Db, third.ID, tasks.AwaitingApproval)
}

func TestCoordinatorWakesAtOnceOnAChildFailure(t *testing.T) {
	var failing, open tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"batch":"1h"}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			failing, open = submit("FAIL"), submit("B")
			return "wait", "watching"
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	gate := make(chan struct{})
	rig.Coord.Mu.Lock()
	rig.Coord.FailAfter = gate
	rig.Coord.Mu.Unlock()
	coordinator := rig.Submit(t)
	rig.Turn(t)
	// The open child reaches its gate before the other one fails, so the digest is stable.
	hubtest.WaitForStatus(t, rig.Db, open.ID, tasks.AwaitingApproval)
	close(gate)
	steps, err := rig.Db.TaskSteps(t.Context(), open.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].TokensIn == nil || steps[0].TokensOut == nil {
		t.Fatalf("open child's steps = %+v, want one step with token usage", steps)
	}
	tokens := *steps[0].TokensIn + *steps[0].TokensOut
	hubtest.WaitForStatus(t, rig.Db, failing.ID, tasks.Failed)
	// No clock advance: a failure skips the batch window while a child is still open.
	prompt := rig.Turn(t)
	_, digest, _ := strings.Cut(prompt, "Coordinator digest (JSON data):\n")
	want := `{"wake":1,"max_wakes":12,"children":[` +
		`{"id":"` + failing.ID + `","workflow":"child","status":"failed","board_id":"FAIL"},` +
		`{"id":"` + open.ID + `","workflow":"child","status":"awaiting_approval","board_id":"B","verdict":"approve"}],` +
		fmt.Sprintf(`"events":[{"child":%q,"kind":"approval_requested","status":"awaiting_approval","workflow":"child","board_id":"B","verdict":"approve","tokens":%d},`, open.ID, tokens) +
		`{"child":"` + failing.ID + `","kind":"child_failed","status":"failed","workflow":"child","board_id":"FAIL","reason":"step review: review crashed"}],` +
		`"notes":"watching"}`
	if digest != want {
		t.Fatalf("digest =\n%s\nwant\n%s", digest, want)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
}

func TestCoordinatorWakesForOutOfScopeWorkOfASucceededChild(t *testing.T) {
	var reporter, open tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"on":["out_of_scope"],"batch":"2m"}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			reporter, open = submit("OOS"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	rig.ApproveChild(t, reporter.ID)
	hubtest.WaitForStatus(t, rig.Db, open.ID, tasks.AwaitingApproval)
	rig.Clock.Advance(2*time.Minute + time.Second)
	digest := hubtest.ParseDigest(t, rig.Turn(t))
	found := false
	for _, event := range digest.Events {
		found = found || (event.Child == reporter.ID && event.Kind == workflows.MailboxOutOfScope && event.OutOfScope == "needs a schema change")
	}
	if !found {
		t.Fatalf("digest events = %+v", digest.Events)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Succeeded)
}
