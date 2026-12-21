package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// Ready closes once startup recovery has committed.
func (s *Hub) Ready() <-chan struct{} { return s.ready }

// Run recovers orphaned attempts and dispatches eligible tasks until ctx ends.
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
	ctx, cancel := context.WithCancel(ctx)
	var poller sync.WaitGroup
	poller.Go(func() { s.runTriggers(ctx) })
	close(s.ready)
	s.schedule(ctx)
	cancel()
	poller.Wait()
	return nil
}

// schedule retains a worker until local teardown has finished, even when the
// durable slot has already been released by an approval or quota pause.
func (s *Hub) schedule(parent context.Context) {
	const maxWorkers = 64
	ctx, cancel := context.WithCancel(parent)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	finished := make(chan tasks.Task, maxWorkers)
	workers := make(map[string]string)
	retire := func(task tasks.Task) {
		if workers[task.ID] == task.AttemptID {
			delete(workers, task.ID)
		}
	}
	maintain := func() {
		if err := s.db.Expire(ctx, s.now()); err != nil && ctx.Err() == nil {
			log.Printf("expire approvals: %v", err)
		}
		s.resumeQuota(ctx)
		if err := s.cleanupTerminal(ctx, workers); err != nil && ctx.Err() == nil {
			log.Printf("cleanup terminal workspaces: %v", err)
		}
	}
	for ctx.Err() == nil {
		// Honor ticks even if completions and new claims are continuously available.
		select {
		case <-tick.C:
			maintain()
		default:
		}
		if len(workers) < maxWorkers && ctx.Err() == nil {
			task, err := s.db.Claim(ctx, slices.Collect(maps.Keys(workers))...)
			if err == nil {
				workerCtx, stop := context.WithCancel(ctx)
				workers[task.ID] = task.AttemptID
				s.notify.start(task.ID, task.AttemptID, stop)
				running.Go(func() {
					s.run(workerCtx, task)
					stop()
					s.notify.clear(task.ID, task.AttemptID)
					finished <- task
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
			maintain()
		case task := <-finished:
			retire(task)
		}
	}
}
