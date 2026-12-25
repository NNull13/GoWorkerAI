package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Cancel durably requests cancellation and signals the owning attempt, if any.
func (h *Hub) Cancel(ctx context.Context, taskID string) error {
	if err := h.db.Cancel(ctx, taskID); err != nil {
		return err
	}
	h.notify.stopTask(taskID)
	h.notify.signal()
	return nil
}

// CancelTree cancels a task and every non-terminal task below it, parents
// first so a launching coordinator stops before its tasks do. It returns the
// IDs it asked to cancel; tasks already finishing or cancelling are skipped.
func (h *Hub) CancelTree(ctx context.Context, taskID string) ([]string, error) {
	cancelled := []string{}
	queue := []string{taskID}
	for seen := map[string]bool{taskID: true}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		task, err := h.db.Get(ctx, id)
		if err != nil {
			return cancelled, err
		}
		if !task.Status.Terminal() && task.Status != tasks.Cancelling {
			switch err := h.Cancel(ctx, id); {
			case err == nil:
				cancelled = append(cancelled, id)
			case !errors.Is(err, storage.ErrConflict): // a conflict means the task finished meanwhile
				return cancelled, err
			}
		}
		children, err := h.db.Children(ctx, id)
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

// MaxPauseReasonBytes bounds the free-text reason of an operator pause.
const MaxPauseReasonBytes = 200

// Pause stops dispatching new work until Resume. Attempts that already hold a
// slot finish; queued, ready and quota-resumed tasks wait. Submissions are
// still queued. Pausing a paused hub keeps the original reason.
func (h *Hub) Pause(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxPauseReasonBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxPauseReasonBytes)}
	}
	h.recovery.Lock()
	defer h.recovery.Unlock()
	return h.db.Pause(ctx, "operator", reason)
}

// PauseAutonomy turns the kill switch on: until ResumeAutonomy the hub takes
// no automatic approval decision, wakes no coordinator, admits no trigger
// item and takes no task an agent submits. What a person asks for still works.
// No automatic decision is in progress once it returns.
func (h *Hub) PauseAutonomy(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxPauseReasonBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxPauseReasonBytes)}
	}
	h.autonomy.Lock()
	defer h.autonomy.Unlock()
	return h.db.SetAutonomy(ctx, true, storage.Autonomy{By: "operator", Why: reason})
}

// ResumeAutonomy turns the kill switch off. Approvals left pending stay with
// a person.
func (h *Hub) ResumeAutonomy(ctx context.Context) error {
	err := h.db.SetAutonomy(ctx, false, storage.Autonomy{By: "operator"})
	if err == nil {
		h.notify.signal()
	}
	return err
}

// autonomyPaused reports the kill switch. An unreadable state counts as
// paused.
func (h *Hub) autonomyPaused(ctx context.Context) bool {
	status, err := h.db.HubStatus(ctx)
	return err != nil || status.AutonomyPaused != nil
}

// Handle marks a failed, interrupted, or cancelled task handled, or
// says that the undelivered work of a succeeded one can stay where it is. It fails with NoteInvalid
// unless note holds 1 to tasks.MaxHandledNoteBytes bytes.
func (h *Hub) Handle(ctx context.Context, taskID, note string) error {
	if len(note) > tasks.MaxHandledNoteBytes {
		return &Error{Kind: NoteInvalid, Err: fmt.Errorf("note is longer than %d bytes", tasks.MaxHandledNoteBytes)}
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return &Error{Kind: NoteInvalid, Err: errors.New("give a note to mark a task handled")}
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
		return h.db.RecordTaskEvent(ctx, taskID, tasks.Event{Kind: tasks.TaskHandled, Data: data})
	}
	return h.db.Handle(ctx, taskID, note)
}

// leavesWork reports whether a task succeeded with work that no delivery took
// or is taking into a branch.
func (h *Hub) leavesWork(ctx context.Context, id string) (bool, error) {
	task, err := h.db.Get(ctx, id)
	if err != nil || task.Status != tasks.Succeeded || task.Delivery == nil {
		return false, err
	}
	last, err := h.db.Deliveries(ctx)
	kind := last[id].Kind
	return kind != tasks.DeliveryStarted && kind != tasks.Delivered, err
}

// Repin moves a task held for a repin to the active revision and queues it
// again, keeping its workspace, completed steps and provider session. The
// active revision must still run the task's workflow on its project, with the
// completed steps first and in the same order, with the decisions it took as
// they were, and accept its inputs.
func (h *Hub) Repin(ctx context.Context, id string) (tasks.Task, error) {
	h.policy.Lock()
	defer h.policy.Unlock()
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if task.Status != tasks.Paused || task.Reason != tasks.PauseConfigChanged {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and not held for a repin", id, task.Status)
	}
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Task{}, err
	}
	pinned, err := h.catalog(revision)
	if err != nil {
		return tasks.Task{}, err
	}
	active, err := h.db.Active(ctx)
	if err != nil {
		return tasks.Task{}, err
	}
	next, err := h.catalog(active)
	if err != nil {
		return tasks.Task{}, err
	}
	taken, err := h.taken(ctx, id, pinned.Workflows[task.Workflow])
	if err != nil {
		return tasks.Task{}, err
	}
	if err := continues(pinned, next, task, taken); err != nil {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s cannot move to the published configuration: %v", id, err)
	}
	task, err = h.db.Repin(ctx, id, active.ID)
	if err == nil {
		h.notify.signal()
	}
	return task, err
}

// continues reports why next cannot continue task where pinned left it.
func continues(pinned, next workflows.Catalog, task tasks.Task, taken workflows.Taken) error {
	if _, ok := workflows.Authority(next, task.Project, task.Workflow); !ok {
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
func (h *Hub) Resume(ctx context.Context) error {
	return h.ResumeRecovery(ctx, false)
}

// ResumeRecovery resumes dispatch, optionally overriding unresolved interruptions.
func (h *Hub) ResumeRecovery(ctx context.Context, force bool) error {
	h.recovery.Lock()
	defer h.recovery.Unlock()
	if err := h.db.ResumeRecovery(ctx, force); err != nil {
		return err
	}
	h.notify.signal()
	return h.resumeLoginPaused(ctx)
}
