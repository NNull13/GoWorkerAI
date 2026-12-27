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

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Ready closes once startup recovery has committed.
func (h *Hub) Ready() <-chan struct{} { return h.ready }

// Stop ends the deliveries and the event streams that requests opened. Run does it
// when its context ends.
func (h *Hub) Stop() { h.stop() }

// Run recovers orphaned attempts and dispatches eligible tasks until ctx ends.
// Call Run once, after acquiring exclusive ownership of the state directory.
func (h *Hub) Run(ctx context.Context) error {
	started := false
	h.runOnce.Do(func() { started = true })
	if !started {
		return errors.New("hub has already run")
	}
	if err := h.recoverTasks(ctx); err != nil {
		return fmt.Errorf("recover task state: %w", err)
	}
	if err := h.ResumeCancels(ctx); err != nil {
		log.Printf("finish the cancellations that were cut: %v", err)
	}
	defer context.AfterFunc(ctx, h.stop)()
	resume := h.RecoverDeliveries(ctx)
	h.ClearRetriedWorkspaces(ctx)
	ctx, cancel := context.WithCancel(ctx)
	var poller sync.WaitGroup
	poller.Go(func() { h.RunTriggers(ctx) })
	poller.Go(func() { h.pruner.Run(ctx) })
	close(h.ready)
	h.schedule(ctx, resume)
	cancel()
	poller.Wait()
	return nil
}

// taskResumes is how many times in a row the same step of a task goes on after
// the daemon was killed. A step that kills the daemon would repeat forever.
const taskResumes = 3

// recoverTasks makes the tasks that a killed daemon left running go on. While
// one of its processes may still write, they wait for a person.
func (h *Hub) recoverTasks(ctx context.Context) error {
	if h.uncertain {
		return h.db.Recover(ctx)
	}
	return h.db.ResumeOrphans(ctx, taskResumes)
}

// schedule retains a worker until local teardown has finished, even when the
// durable slot has already been released by an approval or quota pause. It
// first starts the automatic deliveries that recovery marked to resume.
func (h *Hub) schedule(parent context.Context, resume []string) {
	const maxWorkers = 64
	ctx, cancel := context.WithCancel(parent)
	tick := time.NewTicker(h.MaintenanceEvery)
	defer tick.Stop()
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait(); h.Background.Wait() }()
	for _, id := range resume {
		h.AutoDeliver(ctx, id)
	}
	finished := make(chan tasks.Task, maxWorkers)
	workers := make(map[string]string)
	retire := func(task tasks.Task) {
		if workers[task.ID] == task.AttemptID {
			delete(workers, task.ID)
		}
	}
	var quotaCheck chan struct{}
	maintain := func() {
		if err := h.db.Expire(ctx, h.now()); err != nil && ctx.Err() == nil {
			log.Printf("expire approvals: %v", err)
		}
		h.ResumeQuota(ctx)
		select {
		case <-quotaCheck:
			quotaCheck = nil
		default:
		}
		if quotaCheck == nil {
			done := make(chan struct{})
			quotaCheck = done
			running.Go(func() {
				defer close(done)
				h.CheckQuotaRecovery(ctx)
			})
		}
		h.WakeCoordinators(ctx)
		if err := h.CleanupTerminal(ctx, workers); err != nil && ctx.Err() == nil {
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
		if len(workers) < maxWorkers && ctx.Err() == nil && h.hasRoom(ctx) {
			task, err := h.Claim(ctx, slices.Collect(maps.Keys(workers)))
			if err == nil {
				workerCtx, stop := context.WithCancel(ctx)
				workers[task.ID] = task.AttemptID
				h.notify.Start(task.ID, task.AttemptID, stop)
				running.Go(func() {
					h.Runner.Run(workerCtx, task)
					stop()
					h.notify.Clear(task.ID, task.AttemptID)
					finished <- task
					h.AutoDeliver(ctx, task.ID)
				})
				continue
			}
			if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrPaused) && ctx.Err() == nil {
				log.Printf("claim task: %v", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-h.notify.Wake:
		case <-tick.C:
			maintain()
		case task := <-finished:
			retire(task)
		}
	}
}
