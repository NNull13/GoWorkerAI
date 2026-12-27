package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// maxAcceptance is the bound of intake on acceptance criteria.
const maxAcceptance = 8000

// conflictReturned is the data of a conflict_returned event.
type conflictReturned struct {
	Task string `json:"task"`
	Into string `json:"into"`
}

// ReturnConflict queues a task of the same workflow that resolves the conflicts
// between the approved work of task id and a branch, by default the one of its
// last delivery. While such a task can still be delivered, it returns that one,
// marked as deduplicated. It moves no branch.
func (h *Deliverer) ReturnConflict(ctx context.Context, id, into, source string) (tasks.Task, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if tasks.IsParallelWorkflow(task.Workflow) || task.Status != tasks.Succeeded || task.Delivery == nil {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and has no work to deliver", id, task.Status)
	}
	last, err := h.LastDelivery(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if last != nil && last.State == client.IntegrationDelivered {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s was already delivered into %s", id, last.Into)
	}
	if into == "" && last != nil {
		into = last.Into
	}
	// A dry run needs no confirmation of a protected branch: nothing moves.
	d, err := h.PlanDelivery(ctx, task, client.DeliverTaskRequest{Into: into, DryRun: true}, DeliveredByOperator)
	if err != nil {
		return tasks.Task{}, err
	}
	release, err := h.deliveries.Acquire(ctx, d.project.Root, 1, func() error { return nil })
	if err != nil {
		return tasks.Task{}, err
	}
	defer release()
	open, returned, err := h.openResolution(ctx, id, d.Into)
	if err != nil {
		return tasks.Task{}, err
	}
	if open != nil {
		value, err := h.LastDelivery(ctx, open.ID)
		if err != nil {
			return tasks.Task{}, err
		}
		if value != nil && value.State == client.IntegrationDelivered {
			return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s already delivered the work of task %s into %s", open.ID, id, value.Into)
		}
		open.Deduplicated = true
		return *open, nil
	}
	key := fmt.Sprintf("resolve/%s/%d", id, returned)
	// A daemon that stopped right after it queued the task did not record it.
	// The empty signature only asks who holds the key.
	lost, err := h.Store.Existing(ctx, key, "")
	switch {
	case lost.ID != "":
		resolution, err := h.Resolution(ctx, lost)
		if err != nil || resolution == nil {
			return tasks.Task{}, errors.Join(err, fmt.Errorf("task %s holds the key %s but resolves nothing", lost.ID, key))
		}
		if err := h.recordReturned(ctx, task, lost.ID, resolution.Into); err != nil {
			return tasks.Task{}, err
		}
		dead, err := h.replaceable(ctx, lost)
		if err != nil {
			return tasks.Task{}, err
		}
		if resolution.Into == d.Into && !dead {
			return lost, nil
		}
		key = fmt.Sprintf("resolve/%s/%d", id, returned+1)
	case !errors.Is(err, storage.ErrNotFound):
		return tasks.Task{}, err
	}
	resolution := tasks.ConflictResolution{Of: id, Into: d.Into, Ours: task.Delivery.Commit}
	h.GitLock.Lock()
	resolution.Theirs, resolution.Start, resolution.Files, resolution.Choices, err = d.Git.MergeConflict(ctx, d.project.Root, d.Into,
		task.Delivery.Commit, "goworker: merge "+d.Into+" into "+id+" with conflicts")
	h.GitLock.Unlock()
	if err != nil {
		return tasks.Task{}, &fault.Error{Kind: fault.DeliveryFailed, Err: err}
	}
	if resolution.Start == "" {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "the work of task %s merges cleanly into %s; there is no conflict to resolve", id, d.Into)
	}
	value, _, err := h.Admit(ctx, storage.Request{
		Workflow: task.Workflow, Project: task.Project, Inputs: task.Inputs, Key: key, Source: source,
		BaseTaskID: id, Acceptance: resolutionAcceptance(resolution, task.Acceptance), Resolve: &resolution,
	})
	if err != nil {
		return tasks.Task{}, err
	}
	return value, h.recordReturned(ctx, task, value.ID, d.Into)
}

func (h *Deliverer) recordReturned(ctx context.Context, task tasks.Task, resolver, into string) error {
	data, err := json.Marshal(conflictReturned{Task: resolver, Into: into})
	if err != nil {
		return err
	}
	return h.Store.RecordTaskEvent(context.WithoutCancel(ctx), task.ID, tasks.Event{Kind: tasks.ConflictReturned, Step: task.Step, Data: data})
}

// resolutionAcceptance tells the agents what to resolve, before the criteria of
// the original task.
func resolutionAcceptance(r tasks.ConflictResolution, original string) string {
	lines := []string{
		fmt.Sprintf("%s, but its work conflicts with branch %s. The workspace holds that work merged with the branch: resolve the conflicts, do not redo the task.", tasks.ResolutionStart, r.Into),
		"The intent of both sides is kept, and no conflict marker (<<<<<<<, |||||||, =======, >>>>>>>) is left.",
		"Conflicting files: " + risk.Clip(strings.Join(r.Files, ", "), maxAcceptance/4),
	}
	if len(r.Choices) > 0 {
		lines = append(lines, "These have no markers (deleted or renamed on one side, or binary), so decide what each must be: "+
			risk.Clip(strings.Join(r.Choices, ", "), maxAcceptance/4))
	}
	// The criteria of an earlier resolution end where its own lines did.
	if strings.HasPrefix(original, tasks.ResolutionStart) {
		_, original, _ = strings.Cut(original, originalCriteria)
	}
	if original != "" {
		lines = append(lines, originalCriteria+original)
	}
	return risk.Clip(strings.Join(lines, "\n"), maxAcceptance)
}

// originalCriteria introduces the criteria of the task that was done first.
const originalCriteria = "The work still meets what the task asked for:\n"

// replaceable says that a resolution ended without work to deliver. An
// interrupted one has ended once a person recovered it.
func (h *Deliverer) replaceable(ctx context.Context, task tasks.Task) (bool, error) {
	if task.Status == tasks.Interrupted {
		events, err := h.Store.Events(ctx, task.ID, "reconciled")
		return len(events) > 0, err
	}
	return task.Status == tasks.Failed || task.Status == tasks.Cancelled || task.Status == tasks.TaskRejected, nil
}

// OpenResolution returns the task that resolves the conflicts of task id with
// into and can still be delivered, or nil.
func (h *Deliverer) OpenResolution(ctx context.Context, id, into string) (*tasks.Task, error) {
	open, _, err := h.openResolution(ctx, id, into)
	return open, err
}

// openResolution also counts how often the conflicts of id were returned.
func (h *Deliverer) openResolution(ctx context.Context, id, into string) (*tasks.Task, int, error) {
	returned, err := h.returnedConflicts(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	for _, earlier := range slices.Backward(returned) {
		if earlier.Into != into {
			continue
		}
		task, err := h.Store.Get(ctx, earlier.Task)
		if err != nil {
			return nil, 0, err
		}
		if dead, err := h.replaceable(ctx, task); err != nil {
			return nil, 0, err
		} else if dead {
			break
		}
		if task.Status == tasks.Succeeded {
			// Work with markers left cannot be delivered, so it is replaced too.
			left, err := h.unresolved(ctx, task)
			if err != nil || len(left) > 0 {
				return nil, len(returned), err
			}
		}
		return &task, len(returned), nil
	}
	return nil, len(returned), nil
}

func (h *Deliverer) returnedConflicts(ctx context.Context, id string) ([]conflictReturned, error) {
	events, err := h.Store.Events(ctx, id, tasks.ConflictReturned)
	if err != nil {
		return nil, err
	}
	returned := make([]conflictReturned, len(events))
	for i, event := range events {
		if err := json.Unmarshal(event.Data, &returned[i]); err != nil {
			return nil, fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
	}
	return returned, nil
}

// ResolutionLinks returns the task whose conflicts task resolves, if any, and
// the tasks that resolve its own.
func (h *Deliverer) ResolutionLinks(ctx context.Context, task tasks.Task) (resolves string, resolvedBy []string, err error) {
	resolution, err := h.Resolution(ctx, task)
	if err != nil {
		return "", nil, err
	}
	if resolution != nil {
		resolves = resolution.Of
	}
	returned, err := h.returnedConflicts(ctx, task.ID)
	for _, value := range returned {
		resolvedBy = append(resolvedBy, value.Task)
	}
	return resolves, resolvedBy, err
}

// Resolution returns what task resolves, or nil for any other task.
func (h *Deliverer) Resolution(ctx context.Context, task tasks.Task) (*tasks.ConflictResolution, error) {
	if task.BaseTaskID == "" {
		return nil, nil
	}
	return h.resolutionByID(ctx, task.ID)
}

func (h *Deliverer) resolutionByID(ctx context.Context, id string) (*tasks.ConflictResolution, error) {
	events, err := h.Store.Events(ctx, id, tasks.EventKind(tasks.Queued))
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		var queued struct {
			Resolve *tasks.ConflictResolution `json:"resolve"`
		}
		if len(event.Data) == 0 {
			continue
		}
		if err := json.Unmarshal(event.Data, &queued); err != nil {
			return nil, fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
		if queued.Resolve != nil {
			return queued.Resolve, nil
		}
	}
	return nil, nil
}

// unresolved returns the files of the work of task that still have markers.
func (h *Deliverer) unresolved(ctx context.Context, task tasks.Task) ([]string, error) {
	resolution, err := h.Resolution(ctx, task)
	if err != nil || resolution == nil || task.Delivery == nil {
		return nil, err
	}
	git, ok := h.Workspaces.(integrator)
	if !ok {
		return nil, errors.New("workspace does not support delivery into a branch")
	}
	root, err := h.Catalogs.ProjectRoot(ctx, task)
	if err != nil {
		return nil, err
	}
	return git.Unresolved(ctx, root, task.Delivery.Commit, resolution.Ours, resolution.Theirs)
}

// checkResolved refuses work that still has conflict markers.
func (h *Deliverer) checkResolved(ctx context.Context, d delivery) error {
	left, err := h.unresolved(ctx, d.task)
	if err != nil || len(left) == 0 {
		return err
	}
	return fmt.Errorf("conflict markers are left unresolved in %s; run goworker resolve on the task it resolves", strings.Join(left, ", "))
}
