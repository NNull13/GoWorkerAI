package signals_test

import (
	"context"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
)

func TestNotifierCoalescesWakes(t *testing.T) {
	n := signals.Notifier{Wake: make(chan struct{}, 1)}
	n.Signal()
	n.Signal()
	if got := len(n.Wake); got != 1 {
		t.Fatalf("queued wakes = %d, want 1", got)
	}
}

func TestNotifierStopsOnlyTheActiveTask(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := signals.Notifier{}
	n.Start("active", "attempt", cancel)
	n.StopTask("other")
	if ctx.Err() != nil {
		t.Fatal("cancelled another task")
	}
	n.StopTask("active")
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("active task was not cancelled")
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	n.Start("active", "attempt", cancel)
	n.Clear("active", "old-attempt")
	n.StopTask("active")
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("stale cleanup removed the current cancellation registration")
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	n.Start("active", "attempt", cancel)
	n.Clear("active", "attempt")
	n.StopTask("active")
	if ctx.Err() != nil {
		t.Fatal("cancelled a cleared task")
	}
}
