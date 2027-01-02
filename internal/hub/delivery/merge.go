package delivery

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// PlanMerge says where and how an action of a running task would merge its work.
// It changes nothing, and it allows a protected branch, which the caller has to
// ask a person about.
func (h *Deliverer) PlanMerge(ctx context.Context, task tasks.Task, into, method string) (client.Integration, error) {
	task.Delivery = &tasks.Delivery{}
	d, err := h.PlanDelivery(ctx, task, client.DeliverTaskRequest{Into: into, Method: method, DryRun: true}, DeliveredByOperator)
	return d.Integration, err
}

// MergeWork merges the published work of a running task into a branch, as a
// delivery does. The task branch stays, because the task still has to end on it.
func (h *Deliverer) MergeWork(ctx context.Context, task tasks.Task, work tasks.Delivery, req client.DeliverTaskRequest, actor string) (client.Integration, error) {
	task.Delivery = &work
	req.KeepBranch = true
	return h.DeliverInto(ctx, task, req, actor)
}

// IsProtected reports whether the rails of a task protect a branch.
func (h *Deliverer) IsProtected(ctx context.Context, task tasks.Task, branch string) (bool, error) {
	_, rails, err := h.Catalogs.TaskRails(ctx, task)
	return protectedBranch(rails, branch), err
}

// Target returns the branch that the work of a task goes into when nobody names
// one, or "".
func (h *Deliverer) Target(ctx context.Context, task tasks.Task) (string, error) {
	_, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return "", err
	}
	return h.defaultTarget(ctx, task.ID, rails)
}
