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
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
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
	Monitor       *providers.Monitor
	Deliverer     *delivery.Deliverer
	History       *evidence.History
	GitLock       *sync.Mutex
	PolicyLock    *sync.Mutex
	AdmissionLock *sync.Mutex
	recovery      sync.Mutex
}

// cancelTimeout bounds a cancellation, which goes on when the client that asked
// for it is gone.
const cancelTimeout = 30 * time.Second

// cancelRequest is the data of a CancelRequested event.
type cancelRequest struct {
	Tree bool `json:"tree"`
	Done bool `json:"done"`
}

// Cancel durably requests cancellation of a task and of the ones it waits for,
// those first, and signals their attempts. Cancelling a cancelled task again
// finishes what a failure left open below it.
func (h *Control) Cancel(ctx context.Context, taskID string) error {
	return h.cancel(ctx, taskID, cancelRequest{}, func(ctx context.Context, task tasks.Task) error {
		if task.Status.Terminal() {
			children, err := h.waitedChildren(ctx, taskID)
			if err != nil {
				return err
			}
			if task.Status != tasks.Cancelled || len(children) == 0 {
				return h.cancelOne(ctx, taskID) // says why there is nothing to cancel
			}
		}
		return h.cancelSends(ctx, task)
	})
}

// cancel runs stop with a context that outlives the one of the request. While
// the task has others below it, it records the request before and after.
func (h *Control) cancel(ctx context.Context, taskID string, request cancelRequest, stop func(context.Context, tasks.Task) error) error {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	ctx, end := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer end()
	task, err := h.Store.Get(ctx, taskID)
	if err != nil {
		return err
	}
	children, failure := h.Store.Children(ctx, taskID)
	if len(children) > 0 && !task.Status.Terminal() {
		failure = h.recordCancel(ctx, taskID, request)
	}
	failure = errors.Join(failure, stop(ctx, task))
	if len(children) > 0 && failure == nil {
		request.Done = true
		return h.recordCancel(ctx, taskID, request)
	}
	return failure
}

func (h *Control) recordCancel(ctx context.Context, taskID string, request cancelRequest) error {
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	return h.Store.RecordTaskEvent(ctx, taskID, tasks.Event{Kind: tasks.CancelRequested, Data: data})
}

// ResumeCancels finishes the cancellations that a stopped daemon left half done,
// before any task runs.
func (h *Control) ResumeCancels(ctx context.Context) error {
	list, err := h.Store.List(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]tasks.Task, len(list))
	for _, task := range list {
		byID[task.ID] = task
	}
	seen := make(map[string]bool)
	var failures []error
	for _, open := range list {
		if open.Status.Terminal() {
			continue
		}
		// The task that was cancelled may have ended before the ones below it.
		for task, ok := open, true; ok && !seen[task.ID]; task, ok = byID[task.ParentID] {
			seen[task.ID] = true
			failures = append(failures, h.resumeCancel(ctx, task.ID))
		}
	}
	return errors.Join(failures...)
}

func (h *Control) resumeCancel(ctx context.Context, taskID string) error {
	events, err := h.Store.Events(ctx, taskID, tasks.CancelRequested)
	if err != nil || len(events) == 0 {
		return err
	}
	var last cancelRequest
	if err := json.Unmarshal(events[len(events)-1].Data, &last); err != nil || last.Done {
		return err
	}
	if last.Tree {
		_, err = h.CancelTree(ctx, taskID)
	} else {
		err = h.Cancel(ctx, taskID)
	}
	if errors.Is(err, storage.ErrConflict) {
		return nil // it ended by itself
	}
	return err
}

func (h *Control) cancelOne(ctx context.Context, taskID string) error {
	if err := h.Store.Cancel(ctx, taskID); err != nil {
		return err
	}
	h.Notify.StopTask(taskID)
	h.Notify.Signal()
	return nil
}

// cancelSends cancels the tasks that a task waits for and then the task. It goes
// through all of them after a failure, and also below the ones that are already
// cancelled.
func (h *Control) cancelSends(ctx context.Context, task tasks.Task) error {
	if task.Status.Terminal() && task.Status != tasks.Cancelled {
		return nil
	}
	children, err := h.waitedChildren(ctx, task.ID)
	failures := []error{err}
	for _, id := range children {
		child, err := h.Store.Get(ctx, id)
		if err == nil {
			err = h.cancelSends(ctx, child)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("cancel sent task %s: %w", id, err))
		}
	}
	if !task.Status.Terminal() && task.Status != tasks.Cancelling {
		failures = append(failures, h.cancelOne(ctx, task.ID))
	}
	return errors.Join(failures...)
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
// IDs it asked to cancel, also when some fail; tasks already finishing or
// cancelling are skipped.
func (h *Control) CancelTree(ctx context.Context, taskID string) ([]string, error) {
	cancelled := []string{}
	err := h.cancel(ctx, taskID, cancelRequest{Tree: true}, func(ctx context.Context, _ tasks.Task) error {
		var failures []error
		queue := []string{taskID}
		for seen := map[string]bool{taskID: true}; len(queue) > 0; queue = queue[1:] {
			id := queue[0]
			task, err := h.Store.Get(ctx, id)
			if err == nil && !task.Status.Terminal() && task.Status != tasks.Cancelling {
				err = h.cancelOne(ctx, id)
				if err == nil {
					cancelled = append(cancelled, id)
				} else if errors.Is(err, storage.ErrConflict) {
					err = nil // the task finished meanwhile
				}
			}
			children, childrenErr := h.Store.Children(ctx, id)
			if err := errors.Join(err, childrenErr); err != nil {
				failures = append(failures, fmt.Errorf("cancel task %s: %w", id, err))
			}
			for _, child := range children {
				if !seen[child] {
					seen[child] = true
					queue = append(queue, child)
				}
			}
		}
		return errors.Join(failures...)
	})
	return cancelled, err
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

// Repin moves a task held for a repin, or paused by a usage limit, to the active revision and queues it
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
	if !task.CanRepin() {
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
	if active.ID == task.Revision {
		if task.Reason == tasks.PauseConfigChanged {
			return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s already has the published configuration: give its member another provider first, or wait for the limit", id)
		}
		released, detail, err := h.Monitor.RecoverQuota(ctx, id)
		if err != nil {
			return tasks.Task{}, err
		}
		if !released {
			return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s already has the published configuration: %s. Give its member another provider first, or wait until %s", id, detail, task.ResumeAt.Format(time.RFC3339))
		}
		h.Notify.Signal()
		return h.Store.Get(ctx, id)
	}
	next, err := h.Catalogs.Catalog(active)
	if err != nil {
		return tasks.Task{}, err
	}
	taken, err := h.History.Taken(ctx, id, pinned.TaskWorkflow(task.Project, task.Workflow))
	if err != nil {
		return tasks.Task{}, err
	}
	if err := Continues(pinned, next, task, taken); err != nil {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s cannot move to the published configuration: %v", id, err)
	}
	// The step must not try again the provider whose limit paused it.
	if err := h.Monitor.KeepQuotas(ctx); err != nil {
		return tasks.Task{}, err
	}
	task, err = h.Store.Repin(ctx, id, active.ID)
	if err == nil {
		h.Notify.Signal()
	}
	return task, err
}

// Continues reports why next cannot continue task where pinned left it.
func Continues(pinned, next workflows.Catalog, task tasks.Task, taken workflows.Taken) error {
	if name, _ := task.Branch(); name != "" {
		if _, ok := next.FindWorkflow(task.Workflow); !ok {
			return fmt.Errorf("it no longer has branch %s; publish one that does, or cancel task %s and submit it again", name, task.ParentID)
		}
	}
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
