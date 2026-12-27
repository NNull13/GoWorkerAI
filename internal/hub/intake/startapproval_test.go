package intake_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestStartApprovalHoldsWhatNoPersonAskedFor(t *testing.T) {
	tests := []struct {
		name    string
		off     bool
		change  func(*storage.Request)
		waiting bool
	}{
		{name: "a child of an agent", change: func(*storage.Request) {}, waiting: true},
		{name: "a trigger", change: func(r *storage.Request) { r.ParentTaskID, r.Source = "", "trigger/night" }, waiting: true},
		{name: "a token", change: func(r *storage.Request) { r.ParentTaskID, r.Source = "", "token/bot" }, waiting: true},
		{name: "a person", change: func(r *storage.Request) { r.ParentTaskID, r.Source = "", "" }},
		{name: "a child while it is off", off: true, change: func(*storage.Request) {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			h, db, parent := hubtest.AutonomySubmitHub(t)
			if err := h.SetStartApproval(ctx, !tt.off); err != nil {
				t.Fatal(err)
			}
			request := hubtest.ChildRequest(parent, 1)
			tt.change(&request)
			task, _, err := h.Submit(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := db.Get(ctx, task.ID)
			if err != nil || task.WaitsToStart() != tt.waiting || stored.WaitsToStart() != tt.waiting {
				t.Fatalf("task = %s (%s), stored = %s (%s), %v; want waiting %v", task.Status, task.Reason, stored.Status, stored.Reason, err, tt.waiting)
			}
			if !tt.waiting && stored.Status != tasks.Queued {
				t.Fatalf("status = %s, want queued", stored.Status)
			}
		})
	}
}

func TestDecideStart(t *testing.T) {
	ctx := t.Context()
	h, db, parent := hubtest.AutonomySubmitHub(t)
	if err := h.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	submit := func(n int) tasks.Task {
		task, _, err := h.Submit(ctx, hubtest.ChildRequest(parent, n))
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	approved, rejected, left := submit(1), submit(2), submit(3)

	if task, err := h.DecideStart(ctx, approved.ID, tasks.Approve, ""); err != nil || task.Status != tasks.Queued || task.Reason != "" {
		t.Fatalf("approved = %s (%s), %v", task.Status, task.Reason, err)
	}
	if task, err := h.DecideStart(ctx, rejected.ID, tasks.Reject, " too big "); err != nil || task.Status != tasks.TaskRejected || task.Reason != "too big" {
		t.Fatalf("rejected = %s (%s), %v", task.Status, task.Reason, err)
	}
	for _, id := range []string{approved.ID, rejected.ID, parent.ID} {
		if _, err := h.DecideStart(ctx, id, tasks.Approve, ""); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("second answer to %s = %v, want a conflict", id, err)
		}
	}
	var failure *fault.Error
	if _, err := h.DecideStart(ctx, left.ID, tasks.RequestChanges, ""); !errors.As(err, &failure) || failure.Kind != fault.InputInvalid {
		t.Fatalf("request changes = %v, want invalid input", err)
	}

	// No limit or login brings it back, and turning the switch off starts nothing.
	if err := db.ReadyPaused(ctx, left.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("ready = %v, want a conflict", err)
	}
	if err := h.SetStartApproval(ctx, false); err != nil {
		t.Fatal(err)
	}
	if task, err := db.Get(ctx, left.ID); err != nil || !task.WaitsToStart() {
		t.Fatalf("after turning it off = %s (%s), %v", task.Status, task.Reason, err)
	}
	if err := h.Cancel(ctx, left.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinatorReadsWhyATaskMayNotStart(t *testing.T) {
	ctx := t.Context()
	var first, second tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"on":["child_finished","child_failed"],"batch":"2m","max_wakes":5}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" },
	)
	if err := rig.Hub.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	if _, err := rig.Hub.DecideStart(ctx, first.ID, tasks.Reject, "split it in two"); err != nil {
		t.Fatal(err)
	}
	rig.Clock.Advance(2*time.Minute + time.Second)
	prompt := rig.Turn(t)
	digest := hubtest.ParseDigest(t, prompt)
	if len(digest.Children) != 2 || digest.Children[0].Status != "rejected" || digest.Children[0].Waits != "" ||
		digest.Children[1].ID != second.ID || digest.Children[1].Waits != tasks.PauseStartApproval {
		t.Fatalf("children = %+v", digest.Children)
	}
	if len(digest.Events) != 1 || digest.Events[0].Kind != workflows.MailboxChildFailed || !strings.Contains(prompt, "split it in two") {
		t.Fatalf("prompt = %s", prompt)
	}
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
}
