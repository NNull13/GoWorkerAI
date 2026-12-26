package delivery

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// AutoDeliver starts the delivery that rails.git.integrate asks for once a
// task succeeded, unless autonomy is paused. ctx ends it with the daemon.
func (h *Deliverer) AutoDeliver(ctx context.Context, id string) {
	if !h.startAutoDelivery(ctx, id) {
		h.pending.end(id)
	}
}

// startAutoDelivery reports whether it started a delivery in the background,
// which then ends the task's pending mark itself.
func (h *Deliverer) startAutoDelivery(ctx context.Context, id string) bool {
	// The daemon may already be stopping, and these reads must still work.
	readCtx := context.WithoutCancel(ctx)
	task, err := h.Store.Get(readCtx, id)
	if err != nil || task.Status != tasks.Succeeded || task.Delivery == nil || tasks.IsParallelWorkflow(task.Workflow) {
		return false
	}
	// Only a person moves a branch with the resolution of a conflict.
	if resolution, err := h.Resolution(readCtx, task); err != nil || resolution != nil {
		return false
	}
	_, rails, err := h.Catalogs.TaskRails(readCtx, task)
	switch {
	case err != nil:
	case rails.Git.Integrate == nil:
		err = errors.New("rails.git.integrate was removed before the delivery started")
	case h.Switch.AutonomyPaused(readCtx):
		err = errors.New("autonomy was paused before the delivery started")
	}
	if err != nil {
		h.dropAutoDelivery(readCtx, task, err)
		return false
	}
	h.Background.Go(func() {
		defer h.pending.end(id)
		if _, err := h.DeliverInto(ctx, task, client.DeliverTaskRequest{}, DeliveredAuto); err != nil {
			log.Printf("task %s: automatic delivery: %v", id, err)
		}
	})
	return true
}

// dropAutoDelivery fails on record the delivery that was announced when task
// succeeded and that cause now prevents. Without one there is nothing to say, and
// one that a person started meanwhile is not its own to end.
func (h *Deliverer) dropAutoDelivery(ctx context.Context, task tasks.Task, cause error) {
	last, err := h.LastDelivery(ctx, task.ID)
	if err == nil && (last == nil || last.State != client.IntegrationRunning || last.Actor.Kind != DeliveredAuto) {
		return
	}
	if err == nil {
		err = h.failDelivery(ctx, delivery{Integration: *last, task: task}, cause)
	}
	log.Printf("task %s: automatic delivery: %v", task.ID, err)
}

// failAuto ends an automatic delivery with cause. While the daemon stops, ctx
// is done and cause may be only the stop, such as a check that was killed: the
// delivery then stays started, and the next start resumes it.
func (h *Deliverer) failAuto(ctx context.Context, d delivery, cause error) error {
	if ctx.Err() != nil {
		return &fault.Error{Kind: fault.DeliveryFailed, Err: cause}
	}
	return h.failDelivery(ctx, d, cause)
}

// RecoverDeliveries settles the deliveries that a stopped daemon left
// halfway: the ones whose branch moved are finished, the automatic ones that
// did not land are marked to resume, and the others fail. It returns the tasks
// to resume, which hold their project until AutoDeliver ends the mark.
func (h *Deliverer) RecoverDeliveries(ctx context.Context) (resume []string) {
	last, err := h.Store.Deliveries(ctx)
	if err != nil {
		log.Printf("recover deliveries: %v", err)
		return nil
	}
	for id, event := range last {
		if event.Kind != tasks.DeliveryStarted {
			continue
		}
		again, err := h.recoverDelivery(ctx, id, event)
		if err != nil {
			log.Printf("task %s: recover its delivery: %v", id, err)
		}
		if again {
			resume = append(resume, id)
		}
	}
	return resume
}

func (h *Deliverer) recoverDelivery(ctx context.Context, id string, event tasks.Event) (resume bool, err error) {
	stopped, err := ReadIntegration(event)
	if err != nil {
		return false, err
	}
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return false, err
	}
	pinned, _, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return false, err
	}
	d := delivery{Integration: *stopped, task: task, project: pinned.Projects[task.Project]}
	git, ok := h.Workspaces.(integrator)
	if !ok {
		return false, errors.New("workspace does not support delivery into a branch")
	}
	d.Git = git
	removeErr := h.RemoveWorkspace(ctx, d.project.Root, h.Files.Delivery(id))
	landed, err := h.finishLanded(ctx, d)
	if landed {
		return false, removeErr
	}
	cause := errors.New("the daemon stopped before the delivery finished")
	if err == nil && removeErr == nil && d.Actor.Kind == DeliveredAuto {
		if cause = h.resumeDelivery(ctx, d); cause == nil {
			return true, nil
		}
	}
	_ = h.failDelivery(ctx, d, errors.Join(cause, err))
	return false, removeErr
}

// resumeDelivery records that the automatic delivery of d starts again and
// holds its project. The commit of the cut attempt is not kept: integrate
// builds the merge again from the tip of the target.
func (h *Deliverer) resumeDelivery(ctx context.Context, d delivery) error {
	events, err := h.Store.Events(ctx, d.task.ID, tasks.DeliveryStarted, tasks.DeliveryFailed)
	if err != nil {
		return fmt.Errorf("read the delivery events: %w", err)
	}
	// The announcement and each resume start without a commit.
	stops := 0
	for _, event := range events {
		value, err := ReadIntegration(event)
		switch {
		case err != nil:
			return fmt.Errorf("read the delivery events: %w", err)
		case event.Kind == tasks.DeliveryFailed:
			stops = 0
		case value.Commit == "":
			stops++
		}
	}
	if stops > MaxResumes {
		return fmt.Errorf("the daemon stopped %d times during this delivery", stops)
	}
	d.Commit, d.Log = "", ""
	if err := h.RecordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
		return fmt.Errorf("record the new start: %w", err)
	}
	h.pending.begin(d.task.ID, d.project.Root)
	return nil
}
