// Package coordination wakes the tasks that launch other tasks, and tells them how
// those are.
package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Coordinator parks and wakes tasks that wait for work they launched.
type Coordinator struct {
	Store     storage.Store
	Now       func() time.Time
	Notify    *signals.Notifier
	Catalogs  *catalogs.Catalogs
	Switch    *autonomy.Switch
	Deliverer *delivery.Deliverer
}

// WakeCoordinators readies, ends, or leaves every waiting coordinator.
func (h *Coordinator) WakeCoordinators(ctx context.Context) {
	if h.Switch.AutonomyPaused(ctx) {
		return
	}
	waiting, err := h.Store.DueWakes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list waiting coordinators: %v", err)
		}
		return
	}
	now := h.Now()
	for _, w := range waiting {
		if err := h.wakeCoordinator(ctx, w, now); err != nil && ctx.Err() == nil {
			log.Printf("wake coordinator %s: %v", w.ID, err)
		}
	}
}

func (h *Coordinator) wakeCoordinator(ctx context.Context, w storage.WaitingTask, now time.Time) error {
	cfg, rails, err := h.Catalogs.TaskRails(ctx, w.Task)
	if err != nil {
		return err
	}
	workflow := cfg.Workflows[w.Workflow]
	if w.Step < len(workflow.Steps) && workflow.Steps[w.Step].Kind == workflows.StepWorkflow {
		return h.wakeSend(ctx, w.Task)
	}
	if w.Step >= len(workflow.Steps) || workflow.Steps[w.Step].Wake == nil {
		return h.endWaiting(ctx, w.Task, cfg, tasks.Failed, errors.New("waiting task step has no wake configuration"))
	}
	wake := *workflow.Steps[w.Step].Wake
	switch decideWake(wake, w, now) {
	case wakeNow:
		err := h.Store.Wake(ctx, w.ID, w.Mailbox[len(w.Mailbox)-1].Seq, rails.Budgets.Wakes(wake.MaxWakes))
		if errors.Is(err, storage.ErrWakeLimit) || errors.Is(err, storage.ErrWakeDeferred) || errors.Is(err, storage.ErrAutonomyPaused) {
			// A deferred wake holds the project's queued tasks and is retried
			// at a later tick, once a child frees a reservation.
			return nil
		}
		if err == nil {
			h.Notify.Signal()
		}
		return err
	case wakeIdleDone:
		return h.endWaiting(ctx, w.Task, cfg, tasks.Succeeded, nil)
	default:
		return nil
	}
}

// wakeSend checks the recorded children even if every one finished before
// the parent released its attempt. A park for autonomy has no child list yet.
func (h *Coordinator) wakeSend(ctx context.Context, task tasks.Task) error {
	events, err := h.Store.Events(ctx, task.ID, tasks.EventKind(tasks.Waiting))
	if err != nil {
		return err
	}
	for _, event := range slices.Backward(events) {
		if event.Step != task.Step {
			continue
		}
		var data struct {
			Handoff struct {
				Tasks []string `json:"tasks"`
			} `json:"handoff"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return err
		}
		for _, id := range data.Handoff.Tasks {
			child, err := h.Store.Get(ctx, id)
			if err != nil {
				return err
			}
			if !child.Status.Terminal() {
				return nil
			}
		}
		err = h.Store.WakeSend(ctx, task.ID)
		if errors.Is(err, storage.ErrWakeDeferred) || errors.Is(err, storage.ErrAutonomyPaused) || errors.Is(err, storage.ErrConflict) {
			return nil
		}
		if err == nil {
			h.Notify.Signal()
		}
		return err
	}
	return errors.New("missing workflow wait event")
}

// endWaiting delivers a waiting coordinator's workspace like a finished
// attempt, ends the task and removes the workspace.
func (h *Coordinator) endWaiting(ctx context.Context, task tasks.Task, cfg workflows.Catalog, status tasks.Status, cause error) error {
	root := cfg.Projects[task.Project].Root
	status, reason, work, hold := h.Deliverer.Settle(task, root, status, cause)
	if status == tasks.Succeeded {
		work = h.Deliverer.HoldDelivery(task, root, work)
	}
	if err := h.Store.EndWaiting(ctx, task.ID, status, reason, work, hold); err != nil {
		h.Deliverer.ReleaseDelivery(task.ID)
		return err
	}
	h.Deliverer.DropWorkspace(task.ID, root, status)
	h.Notify.Signal()
	h.Deliverer.AutoDeliver(ctx, task.ID)
	return nil
}

// ParkCoordinator moves a coordinator whose handoff says next "wait" to
// waiting, writing the step's pending usage in the same transaction. It
// reports false when the handoff says "done" and the step should advance.
func (h *Coordinator) ParkCoordinator(ctx context.Context, task tasks.Task, data workflows.StepEvidence, usage ...storage.StepUsage) (bool, error) {
	if !data.Handoff {
		return false, errors.New("wake step returned no typed handoff")
	}
	next, err := workflows.WakeNext(data.Output)
	if err != nil || next != workflows.WakeNextWait {
		return false, err
	}
	if err := h.Store.Park(ctx, task.ID, task.AttemptID, json.RawMessage(data.Output), usage...); err != nil {
		return false, err
	}
	return true, nil
}
