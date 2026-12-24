package hub

import (
	"context"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// holdCheckSlot waits for a free check slot of the task's project and returns
// how long it waited, zero when a slot was free. A task that has to wait records
// check_queued and stays running: the wait is not a failure and uses no fix
// attempt. A paused hub changes nothing, because tasks that already run finish.
func (h *Hub) holdCheckSlot(ctx context.Context, task tasks.Task, project workflows.Project, step workflows.Step, index int) (func(), time.Duration, error) {
	var waitStart time.Time
	release, err := h.checkSlots.Acquire(ctx, task.Project, project.Check.MaxParallel, func() error {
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
