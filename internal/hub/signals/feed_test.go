package signals_test

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
)

func TestFeedBroadcastsToCurrentWaiters(t *testing.T) {
	var feed signals.Feed
	feed.Signal()
	first, second := feed.Watch(""), feed.Watch("")
	feed.Signal()
	for _, waiter := range []<-chan struct{}{first, second} {
		select {
		case <-waiter:
		default:
			t.Fatal("waiter did not receive the signal")
		}
	}
	select {
	case <-feed.Watch(""):
		t.Fatal("new waiter saw an earlier signal")
	default:
	}
}

func TestFeedSignalsOnlyMatchingTask(t *testing.T) {
	var feed signals.Feed
	all, first, second := feed.Watch(""), feed.Watch("first"), feed.Watch("second")
	feed.SignalTasks([]string{"first"})
	select {
	case <-all:
	default:
		t.Fatal("global waiter not signaled")
	}
	select {
	case <-first:
	default:
		t.Fatal("matching waiter not signaled")
	}
	select {
	case <-second:
		t.Fatal("unrelated waiter signaled")
	default:
	}
}

// A window keeps a long read open all the time. It must not hold up a daemon
// that stops.
func TestEventsStopWaitingWhenTheHubStops(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir(), Specs: hubtest.Adapters()})
	done := make(chan error, 1)
	go func() {
		_, err := h.Events(t.Context(), 0, 10, time.Minute, "")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("events answered before the stop: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	h.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("events kept waiting after the stop")
	}
}
