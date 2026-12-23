package hub

import (
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestCancelTreeCancelsAWaitingCoordinatorAndItsChildren(t *testing.T) {
	var first, second tasks.Task
	rig := newCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	waitForStatus(t, rig.db, first.ID, tasks.AwaitingApproval)
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)

	cancelled, err := rig.hub.CancelTree(t.Context(), coordinator.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{coordinator.ID, first.ID, second.ID} {
		if !slices.Contains(cancelled, id) {
			t.Errorf("cancelled = %v, missing %s", cancelled, id)
		}
		waitForStatus(t, rig.db, id, tasks.Cancelled)
	}
}

func TestPauseHoldsACoordinatorWakeUntilResume(t *testing.T) {
	var first, second tasks.Task
	rig := newCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" },
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	rig.approveChild(t, first.ID) // B stays open, so the wake waits for the batch window
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)

	if err := rig.hub.Pause(t.Context(), "freeze"); err != nil {
		t.Fatal(err)
	}
	rig.clock.Advance(2*time.Minute + time.Second)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Ready) // woken, queued like any task
	select {
	case <-rig.coord.prompts:
		t.Fatal("a coordinator ran while the hub was paused")
	case <-time.After(1500 * time.Millisecond):
	}
	if err := rig.hub.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
}
