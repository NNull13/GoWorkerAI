// Package control is what an operator does to running work: cancel, pause, handle,
// repin and recover it.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Control applies the orders of an operator.
type Control struct {
	Store         storage.Store
	Workspaces    workspaces.Workspace
	Files         statedir.Dir
	Notify        *signals.Notifier
	Catalogs      *catalogs.Catalogs
	Deliverer     *delivery.Deliverer
	History       *evidence.History
	GitLock       *sync.Mutex
	PolicyLock    *sync.Mutex
	AdmissionLock *sync.Mutex
	recovery      sync.Mutex
}

// Cancel durably requests cancellation and signals the owning attempt, if any.
func (h *Control) Cancel(ctx context.Context, taskID string) error {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	task, err := h.Store.Get(ctx, taskID)
	if err != nil {
		return err
	}
	if task.Status.Terminal() || task.Status == tasks.Cancelling {
		return h.cancelOne(ctx, taskID)
	}
	return h.cancelSendTree(ctx, taskID)
}

func (h *Control) cancelOne(ctx context.Context, taskID string) error {
	if err := h.Store.Cancel(ctx, taskID); err != nil {
		return err
	}
	h.Notify.StopTask(taskID)
	h.Notify.Signal()
	return nil
}

func (h *Control) cancelSendTree(ctx context.Context, taskID string) error {
	children, lookupErr := h.waitedChildren(ctx, taskID)
	var failures []error
	if lookupErr != nil {
		failures = append(failures, lookupErr)
	}
	for _, id := range children {
		child, err := h.Store.Get(ctx, id)
		if err == nil && (child.Status.Terminal() || child.Status == tasks.Cancelling) {
			continue
		}
		if err == nil {
			err = h.cancelSendTree(ctx, id)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("cancel sent task %s: %w", id, err))
		}
	}
	return errors.Join(append(failures, h.cancelOne(ctx, taskID))...)
}

// waitedChildren includes interrupted batches whose admissions committed
// before the parent could record the complete batch.
func (h *Control) waitedChildren(ctx context.Context, taskID string) ([]string, error) {
	children, err := h.Store.Children(ctx, taskID)
	if err != nil || len(children) == 0 {
		return nil, err
	}
	events, err := h.Store.Events(ctx, taskID, tasks.TasksSent)
	if err != nil {
		return nil, err
	}
	waited := make(map[string]bool)
	for _, event := range events {
		var sent tasks.SentTasks
		if err := json.Unmarshal(event.Data, &sent); err != nil {
			return nil, err
		}
		if sent.Wait {
			for _, id := range sent.Tasks {
				waited[id] = true
			}
		}
	}
	var ids []string
	var problems []error
	for _, id := range children {
		if !waited[id] {
			events, err := h.Store.Events(ctx, id, tasks.EventKind(tasks.Queued))
			if err != nil {
				problems = append(problems, fmt.Errorf("read admission of %s: %w", id, err))
				continue
			}
			if len(events) > 0 {
				var admission struct {
					Wait bool `json:"wait_for_child"`
				}
				if err := json.Unmarshal(events[0].Data, &admission); err != nil {
					problems = append(problems, fmt.Errorf("read admission of %s: %w", id, err))
					continue
				}
				waited[id] = admission.Wait
			}
		}
		if waited[id] {
			ids = append(ids, id)
		}
	}
	return ids, errors.Join(problems...)
}

// CancelTree cancels a task and every non-terminal task below it, parents
// first so a launching coordinator stops before its tasks do. It returns the
// IDs it asked to cancel; tasks already finishing or cancelling are skipped.
func (h *Control) CancelTree(ctx context.Context, taskID string) ([]string, error) {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	cancelled := []string{}
	queue := []string{taskID}
	for seen := map[string]bool{taskID: true}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		task, err := h.Store.Get(ctx, id)
		if err != nil {
			return cancelled, err
		}
		if !task.Status.Terminal() && task.Status != tasks.Cancelling {
			switch err := h.cancelOne(ctx, id); {
			case err == nil:
				cancelled = append(cancelled, id)
			case !errors.Is(err, storage.ErrConflict): // a conflict means the task finished meanwhile
				return cancelled, err
			}
		}
		children, err := h.Store.Children(ctx, id)
		if err != nil {
			return cancelled, err
		}
		for _, child := range children {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return cancelled, nil
}

// Pause stops dispatching new work until Resume. Attempts that already hold a
// slot finish; queued, ready and quota-resumed tasks wait. Submissions are
// still queued. Pausing a paused hub keeps the original reason.
func (h *Control) Pause(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > autonomy.MaxPauseReasonBytes {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", autonomy.MaxPauseReasonBytes)}
	}
	h.recovery.Lock()
	defer h.recovery.Unlock()
	return h.Store.Pause(ctx, "operator", reason)
}

// Handle marks a failed, interrupted, or cancelled task handled, or
// says that the undelivered work of a succeeded one can stay where it is. It fails with NoteInvalid
// unless note holds 1 to tasks.MaxHandledNoteBytes bytes.
func (h *Control) Handle(ctx context.Context, taskID, note string) error {
	if len(note) > tasks.MaxHandledNoteBytes {
		return &fault.Error{Kind: fault.NoteInvalid, Err: fmt.Errorf("note is longer than %d bytes", tasks.MaxHandledNoteBytes)}
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return &fault.Error{Kind: fault.NoteInvalid, Err: errors.New("give a note to mark a task handled")}
	}
	leaves, err := h.leavesWork(ctx, taskID)
	if err != nil {
		return err
	}
	if leaves {
		data, err := json.Marshal(map[string]string{"note": note})
		if err != nil {
			return err
		}
		return h.Store.RecordTaskEvent(ctx, taskID, tasks.Event{Kind: tasks.TaskHandled, Data: data})
	}
	return h.Store.Handle(ctx, taskID, note)
}

// leavesWork reports whether a task succeeded with work that no delivery took
// or is taking into a branch.
func (h *Control) leavesWork(ctx context.Context, id string) (bool, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil || task.Status != tasks.Succeeded || task.Delivery == nil {
		return false, err
	}
	last, err := h.Store.Deliveries(ctx)
	kind := last[id].Kind
	return kind != tasks.DeliveryStarted && kind != tasks.Delivered, err
}

// Repin moves a task held for a repin to the active revision and queues it
// again, keeping its workspace, completed steps and provider session. The
// active revision must still run the task's workflow on its project, with the
// completed steps first and in the same order, with the decisions it took as
// they were, and accept its inputs.
func (h *Control) Repin(ctx context.Context, id string) (tasks.Task, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if tasks.IsParallelWorkflow(task.Workflow) {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "parallel branches use the revision of their parent")
	}
	if task.Status != tasks.Paused || task.Reason != tasks.PauseConfigChanged {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and not held for a repin", id, task.Status)
	}
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Task{}, err
	}
	pinned, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return tasks.Task{}, err
	}
	active, err := h.Store.Active(ctx)
	if err != nil {
		return tasks.Task{}, err
	}
	next, err := h.Catalogs.Catalog(active)
	if err != nil {
		return tasks.Task{}, err
	}
	taken, err := h.History.Taken(ctx, id, pinned.Workflows[task.Workflow])
	if err != nil {
		return tasks.Task{}, err
	}
	if err := continues(pinned, next, task, taken); err != nil {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s cannot move to the published configuration: %v", id, err)
	}
	task, err = h.Store.Repin(ctx, id, active.ID)
	if err == nil {
		h.Notify.Signal()
	}
	return task, err
}

// continues reports why next cannot continue task where pinned left it.
func continues(pinned, next workflows.Catalog, task tasks.Task, taken workflows.Taken) error {
	if _, ok := authority.Of(next, task.Project, task.Workflow); !ok {
		return fmt.Errorf("workflow %s does not run on project %s", task.Workflow, task.Project)
	}
	workflow := next.TaskWorkflow(task.Project, task.Workflow)
	if !pinned.TaskWorkflow(task.Project, task.Workflow).Continues(workflow, taken, task.Step) {
		return errors.New("the steps it completed changed")
	}
	if _, err := workflow.ValidateInputs(task.Inputs); err != nil {
		return fmt.Errorf("its inputs are invalid: %w", err)
	}
	return nil
}

// Resume lifts the durable pause on dispatch.
func (h *Control) Resume(ctx context.Context) error {
	return h.ResumeRecovery(ctx, false)
}

// ResumeRecovery resumes dispatch, optionally overriding unresolved interruptions.
func (h *Control) ResumeRecovery(ctx context.Context, force bool) error {
	h.recovery.Lock()
	defer h.recovery.Unlock()
	if err := h.Store.ResumeRecovery(ctx, force); err != nil {
		return err
	}
	h.Notify.Signal()
	return h.resumeLoginPaused(ctx)
}

// Status returns the durable dispatch state and active configuration.
func (h *Control) Status(ctx context.Context) (storage.HubStatus, error) {
	return h.Store.HubStatus(ctx)
}

// resumeLoginPaused queues the tasks that wait for a provider login. The
// operator runs it with goworker resume after logging in; a task that fails
// again for the same reason pauses again.
func (h *Control) resumeLoginPaused(ctx context.Context) error {
	waiting, err := h.Store.LoginPaused(ctx)
	if err != nil {
		return err
	}
	for _, task := range waiting {
		if err := h.Store.ReadyPaused(ctx, task.ID); err != nil {
			log.Printf("resume task %s after login: %v", task.ID, err)
		}
	}
	h.Notify.Signal()
	return nil
}
