package hub

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// checkSlots limits how many tasks of a project run its check command at once.
// The zero value is ready to use. A slot set is keyed by project and limit, so a
// revision that changes check.max_parallel starts a fresh set while checks that
// began under the old one finish against it.
type checkSlots struct {
	mu    sync.Mutex
	slots map[checkSlotKey]chan struct{}
}

type checkSlotKey struct {
	project string
	limit   int
}

func (c *checkSlots) channel(project string, limit int) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := checkSlotKey{project, limit}
	if c.slots[key] == nil {
		if c.slots == nil {
			c.slots = make(map[checkSlotKey]chan struct{})
		}
		c.slots[key] = make(chan struct{}, limit)
	}
	return c.slots[key]
}

// acquire blocks until the project has a free check slot and returns its release
// function. queued runs once, only when the caller has to wait; an error from it
// abandons the wait. Cancelling ctx stops the wait.
func (c *checkSlots) acquire(ctx context.Context, project string, limit int, queued func() error) (func(), error) {
	slots := c.channel(project, max(1, limit))
	release := func() { <-slots }
	select {
	case slots <- struct{}{}:
		return release, nil
	default:
	}
	if err := queued(); err != nil {
		return nil, err
	}
	select {
	case slots <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// holdCheckSlot waits for a free check slot of the task's project and returns
// how long it waited, zero when a slot was free. A task that has to wait records
// check_queued and stays running: the wait is not a failure and uses no fix
// attempt. A paused hub changes nothing, because tasks that already run finish.
func (h *Hub) holdCheckSlot(ctx context.Context, task tasks.Task, project workflows.Project, step workflows.Step, index int) (func(), time.Duration, error) {
	var waitStart time.Time
	release, err := h.checkSlots.acquire(ctx, task.Project, project.Check.MaxParallel, func() error {
		waitStart = h.now()
		return h.recordStepObservation(ctx, task, tasks.CheckQueued, index, struct {
			Step string `json:"step"`
		}{step.ID})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("step %s: wait for a check slot: %w", step.ID, err)
	}
	if waitStart.IsZero() {
		return release, 0, nil
	}
	// A wait shorter than a millisecond still counts, so queued_ms is present
	// exactly when check_queued was recorded.
	return release, max(h.now().Sub(waitStart), time.Millisecond), nil
}
