package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// LastDelivery returns the recorded state of a task's delivery, or nil.
func (h *Deliverer) LastDelivery(ctx context.Context, id string) (*client.Integration, error) {
	events, err := h.Store.Events(ctx, id, tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return ReadIntegration(events[len(events)-1])
}

// ReadIntegration decodes a delivery event.
func ReadIntegration(event tasks.Event) (*client.Integration, error) {
	var value client.Integration
	if err := json.Unmarshal(event.Data, &value); err != nil {
		return nil, fmt.Errorf("decode %s event: %w", event.Kind, err)
	}
	switch event.Kind {
	case tasks.Delivered:
		value.State = client.IntegrationDelivered
	case tasks.DeliveryFailed:
		value.State = client.IntegrationFailed
	default:
		value.State = client.IntegrationRunning
	}
	value.At = &event.At
	return &value, nil
}

// Integration returns where a task's work stands on its way into a branch,
// or nil if the task left no work.
func (h *Deliverer) Integration(ctx context.Context, task tasks.Task) (*client.Integration, error) {
	if task.Status != tasks.Succeeded || task.Delivery == nil {
		return nil, nil
	}
	value, err := h.LastDelivery(ctx, task.ID)
	if err != nil || value != nil && value.State != client.IntegrationFailed {
		return value, err
	}
	pinned, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return nil, err
	}
	if value == nil {
		value = &client.Integration{State: client.IntegrationPending}
		if value.Into, err = h.defaultTarget(ctx, task.ID, rails); err != nil {
			return nil, err
		}
	}
	// A failed delivery can be repeated, under the rails of today.
	markProtected(value, rails, pinned.Projects[task.Project])
	return value, nil
}

// ReadyWork is finished work that waits on its own branch.
type ReadyWork struct {
	Task tasks.Task
	// Into is the branch that a delivery uses by default, empty if there is none.
	Into string
}

// ReadyToDeliver picks from list, newest first, the succeeded tasks whose work a
// person can still deliver. last holds the last delivery event of each task. It
// leaves out the work that a later task built on, which comes with that task,
// and the work whose branch a person deleted or merged with git.
func (h *Deliverer) ReadyToDeliver(ctx context.Context, list []tasks.Task, last map[string]tasks.Event) []ReadyWork {
	base := make(map[string]string, len(list))
	carried := map[string]bool{}
	for _, task := range list {
		base[task.ID] = task.BaseTaskID
		if task.Status != tasks.Succeeded || task.Delivery == nil {
			continue
		}
		for id := task.BaseTaskID; id != "" && !carried[id]; id = base[id] {
			carried[id] = true
		}
	}
	var ready []ReadyWork
	waits := map[target]func(branch string) bool{}
	for _, task := range slices.Backward(list) {
		_, touched := last[task.ID]
		if task.Status != tasks.Succeeded || task.Delivery == nil || touched || carried[task.ID] || tasks.IsParallelWorkflow(task.Workflow) {
			continue
		}
		work, root := h.readyWork(ctx, task)
		to := target{root: root, branch: work.Into}
		if waits[to] == nil {
			waits[to] = h.undelivered(ctx, to)
		}
		if waits[to](task.Delivery.Branch) {
			ready = append(ready, work)
		}
	}
	return ready
}

// undelivered asks git once which task branches are not in a target. Without
// an answer it says that every branch waits, so no work gets lost from sight.
func (h *Deliverer) undelivered(ctx context.Context, to target) func(branch string) bool {
	all := func(string) bool { return true }
	git, ok := h.Workspaces.(integrator)
	if !ok || to.root == "" {
		return all
	}
	open, err := git.Undelivered(ctx, to.root, BranchPrefix, to.branch)
	if err != nil {
		return all
	}
	return func(branch string) bool { return slices.Contains(open, branch) }
}

// readyWork finds the default target of a task and the root of its project.
// Both are empty when its configuration cannot be read.
func (h *Deliverer) readyWork(ctx context.Context, task tasks.Task) (work ReadyWork, root string) {
	work.Task = task
	pinned, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return work, ""
	}
	if into, err := h.defaultTarget(ctx, task.ID, rails); err == nil {
		work.Into = into
	}
	return work, pinned.Projects[task.Project].Root
}
