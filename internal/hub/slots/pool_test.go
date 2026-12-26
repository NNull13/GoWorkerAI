package slots

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestPoolAcquire(t *testing.T) {
	var pool Pool
	queued := func() error { return errors.New("must not queue") }
	first, err := pool.Acquire(t.Context(), "repo", 2, queued)
	if err != nil {
		t.Fatal(err)
	}
	second, err := pool.Acquire(t.Context(), "repo", 2, queued)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pool.Acquire(t.Context(), "other", 1, queued)
	if err != nil {
		t.Fatalf("another project shares no slots: %v", err)
	}
	other()

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	waiting := make(chan struct{})
	var cancelErr error
	wg.Go(func() {
		_, cancelErr = pool.Acquire(ctx, "repo", 2, func() error { close(waiting); return nil })
	})
	<-waiting
	cancel()
	wg.Wait()
	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("cancelled wait = %v, want context.Canceled", cancelErr)
	}

	granted := make(chan struct{})
	waiting = make(chan struct{})
	wg.Go(func() {
		release, err := pool.Acquire(t.Context(), "repo", 2, func() error { close(waiting); return nil })
		if err == nil {
			release()
		}
		close(granted)
	})
	<-waiting
	first()
	<-granted
	second()
}
