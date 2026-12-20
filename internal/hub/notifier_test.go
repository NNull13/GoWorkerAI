package hub

import (
	"context"
	"testing"
)

func TestNotifierCoalescesWakes(t *testing.T) {
	n := notifier{wake: make(chan struct{}, 1)}
	n.signal()
	n.signal()
	if got := len(n.wake); got != 1 {
		t.Fatalf("queued wakes = %d, want 1", got)
	}
}

func TestNotifierStopsOnlyTheActiveTask(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := notifier{}
	n.start("active", cancel)
	n.stopTask("other")
	if ctx.Err() != nil {
		t.Fatal("cancelled another task")
	}
	n.stopTask("active")
	if ctx.Err() != context.Canceled {
		t.Fatal("active task was not cancelled")
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	n.start("active", cancel)
	n.clear()
	n.stopTask("active")
	if ctx.Err() != nil {
		t.Fatal("cancelled a cleared task")
	}
}
