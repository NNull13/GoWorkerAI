package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
)

// Ready closes once startup recovery has committed.
func (s *Hub) Ready() <-chan struct{} { return s.ready }

// Run recovers orphaned attempts and dispatches tasks serially until ctx ends.
// Call Run once, after acquiring exclusive ownership of the state directory.
func (s *Hub) Run(ctx context.Context) error {
	started := false
	s.runOnce.Do(func() { started = true })
	if !started {
		return errors.New("hub has already run")
	}
	if err := s.db.Recover(ctx); err != nil {
		return fmt.Errorf("recover task state: %w", err)
	}
	close(s.ready)
	s.schedule(ctx)
	return nil
}

// schedule dispatches one task at a time. The task runs on its own goroutine so
// approval expiry and paused-task resumption keep working while it runs.
func (s *Hub) schedule(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var running sync.WaitGroup
	defer running.Wait()
	finished := make(chan struct{}, 1)
	busy := false
	for ctx.Err() == nil {
		if err := s.db.Expire(ctx, s.now()); err != nil && ctx.Err() == nil {
			log.Printf("expire approvals: %v", err)
		}
		s.resumeQuota(ctx)
		if !busy {
			// Cleanup waits for an idle slot so it cannot race the running task's own cleanup.
			if err := s.cleanupTerminal(ctx); err != nil && ctx.Err() == nil {
				log.Printf("cleanup terminal workspaces: %v", err)
				select {
				case <-ctx.Done():
				case <-tick.C:
				}
				continue
			}
			task, err := s.db.Claim(ctx)
			if err == nil {
				busy = true
				running.Go(func() {
					s.run(ctx, task)
					finished <- struct{}{}
				})
				continue
			}
			if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrPaused) && ctx.Err() == nil {
				log.Printf("claim task: %v", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-s.notify.wake:
		case <-tick.C:
		case <-finished:
			busy = false
		}
	}
}
