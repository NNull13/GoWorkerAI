package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

type recoveryWorkspace interface {
	HasChanges(ctx context.Context, project, path, artifacts string) (bool, error)
	RecoverCommit(ctx context.Context, project, path, artifacts, branch string) (name, commit string, err error)
}

// Recovery describes the retained state and choices for an interrupted task.
type Recovery struct {
	Workspace    string
	HasChanges   *bool
	ChangesError string
	ProcessGroup string
	Events       []tasks.Event
	Actions      []string
	Reconciled   bool
}

func (h *Control) recoveryTask(ctx context.Context, id string) (tasks.Task, []tasks.Event, bool, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, nil, false, err
	}
	if task.Status != tasks.Interrupted {
		return task, nil, false, storage.Describe(storage.ErrConflict, "task %s is not interrupted", id)
	}
	events, err := h.Store.Events(ctx, id)
	if err != nil {
		return task, nil, false, err
	}
	reconciled := false
	for _, event := range events {
		if event.Kind == "reconciled" {
			reconciled = true
		}
	}
	return task, events, reconciled, nil
}

// Recovery reports the retained workspace and recent audit history.
func (h *Control) Recovery(ctx context.Context, id string) (Recovery, error) {
	h.recovery.Lock()
	defer h.recovery.Unlock()
	task, events, reconciled, err := h.recoveryTask(ctx, id)
	if err != nil {
		return Recovery{}, err
	}
	out := Recovery{ProcessGroup: "unknown", Events: events, Reconciled: reconciled, Actions: []string{}}
	if len(events) > 20 {
		out.Events = events[len(events)-20:]
	}
	if !reconciled {
		resolution, err := h.Deliverer.Resolution(ctx, task)
		if err != nil {
			return Recovery{}, err
		}
		out.Actions = []string{"discard", "keep"}
		if !tasks.IsParallelWorkflow(task.Workflow) && resolution == nil {
			out.Actions = append(out.Actions, "retry")
		}
	}
	path := h.Files.Workspace(task.ID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return Recovery{}, err
	}
	if !info.IsDir() {
		return Recovery{}, fmt.Errorf("workspace is not a directory: %s", path)
	}
	ws, ok := h.Workspaces.(recoveryWorkspace)
	if !ok {
		return Recovery{}, errors.New("workspace does not support recovery inspection")
	}
	out.Workspace = path
	var changed bool
	root, err := h.Catalogs.ProjectRoot(ctx, task)
	if err == nil {
		changed, err = ws.HasChanges(ctx, root, path, h.Files.TaskArtifacts(task.ID))
	}
	if err != nil {
		if ctx.Err() != nil {
			return Recovery{}, ctx.Err()
		}
		out.ChangesError = err.Error()
		return out, nil
	}
	out.HasChanges = &changed
	return out, nil
}

// RecoveryActionResult identifies the result of a recovery decision.
type RecoveryActionResult struct {
	Task   tasks.Task
	Branch string
	Commit string
}

// RecoverAction applies one recovery choice to an unreconciled interrupted task.
func (h *Control) RecoverAction(ctx context.Context, id, action string) (RecoveryActionResult, error) {
	h.recovery.Lock()
	defer h.recovery.Unlock()
	task, _, reconciled, err := h.recoveryTask(ctx, id)
	if err != nil {
		return RecoveryActionResult{}, err
	}
	if reconciled {
		return RecoveryActionResult{}, storage.Describe(storage.ErrConflict, "task %s is already reconciled", id)
	}
	if action != "discard" && action != "keep" && action != "retry" {
		return RecoveryActionResult{}, storage.Describe(storage.ErrConflict, "unknown recovery action")
	}
	fields := map[string]string{}
	remove := func() {}
	if action == "retry" {
		if tasks.IsParallelWorkflow(task.Workflow) {
			return RecoveryActionResult{}, storage.Describe(storage.ErrConflict, "a parallel branch cannot be retried on its own; submit its parent workflow again")
		}
		// The replacement would start without the merge.
		resolution, err := h.Deliverer.Resolution(ctx, task)
		if err != nil {
			return RecoveryActionResult{}, err
		}
		if resolution != nil {
			return RecoveryActionResult{}, storage.Describe(storage.ErrConflict, "task %s resolves a conflict and cannot be retried; recover it with discard or keep, then run goworker resolve %s", id, resolution.Of)
		}
		var saveErr error
		if remove, saveErr = h.saveRetried(context.WithoutCancel(ctx), task); saveErr != nil {
			status, err := h.Store.HubStatus(ctx)
			if err != nil {
				return RecoveryActionResult{}, err
			}
			// Reconciling a retained task would take away the only notice of its unsaved work.
			if slices.Contains(status.Retained, task.ID) {
				return RecoveryActionResult{}, storage.Describe(delivery.ErrWorkNotSaved, "the work of task %s still cannot be saved, so it was not retried. Nothing was lost: the work is in its workspace. Free up disk space or restore access to its files, then try again. goworker recover show %s inspects it", id, id)
			}
		}
	} else {
		root, err := h.Catalogs.ProjectRoot(ctx, task)
		if err != nil {
			return RecoveryActionResult{}, err
		}
		path := h.Files.Workspace(task.ID)
		if info, statErr := os.Lstat(path); statErr == nil && !info.IsDir() {
			return RecoveryActionResult{}, fmt.Errorf("workspace is not a directory: %s", path)
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return RecoveryActionResult{}, statErr
		}
		if err := h.reconcileWorkspace(ctx, task.ID, root, path, action, fields); err != nil {
			return RecoveryActionResult{}, err
		}
	}
	replacement, err := h.Store.Reconcile(ctx, id, action, fields)
	if err == nil {
		h.Notify.Signal()
		remove()
	}
	return RecoveryActionResult{Task: replacement, Branch: fields["branch"], Commit: fields["commit"]}, err
}

// saveRetried saves the changes of an interrupted task that another one is about
// to replace, as the partial work of a failed task. It returns a function that
// removes the workspace once the replacement exists. A workspace whose changes
// cannot be saved stays: err says why, and remove only logs it.
func (h *Control) saveRetried(ctx context.Context, task tasks.Task) (remove func(), err error) {
	path := h.Files.Workspace(task.ID)
	stays := func(err error) { log.Printf("task %s: the workspace of the retried task stays: %v", task.ID, err) }
	root, err := h.Catalogs.ProjectRoot(ctx, task)
	if err == nil {
		err = h.Deliverer.PreserveFailedWork(ctx, task, root, path)
	}
	if err != nil {
		return func() { stays(err) }, err
	}
	return func() {
		if err := h.Deliverer.RemoveTaskWorkspace(ctx, task.ID, root); err != nil {
			stays(err)
		}
	}, nil
}

// ClearRetriedWorkspaces removes the workspaces that a daemon left when it
// stopped between a retry and their removal.
func (h *Control) ClearRetriedWorkspaces(ctx context.Context) {
	entries, err := os.ReadDir(h.Files.Workspaces())
	if err != nil {
		return // none was created yet, or the first task reports it
	}
	for _, entry := range entries {
		// A workspace that was still being created has a suffix.
		id, _, _ := strings.Cut(entry.Name(), ".")
		task, _, reconciled, err := h.recoveryTask(ctx, id)
		if err == nil && reconciled {
			remove, _ := h.saveRetried(ctx, task) // remove logs a failed save
			remove()
		}
	}
}

// RecoverAction owns recovery before this method takes the Git lock.
func (h *Control) reconcileWorkspace(ctx context.Context, id, root, path, action string, fields map[string]string) error {
	if action == "discard" {
		return h.Deliverer.RemoveTaskWorkspace(ctx, id, root)
	}
	ws, ok := h.Workspaces.(recoveryWorkspace)
	if !ok {
		return errors.New("workspace does not support recovery commits")
	}
	artifacts := h.Files.TaskArtifacts(id)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	h.GitLock.Lock()
	branch, commit, err := ws.RecoverCommit(ctx, root, path, artifacts, delivery.RecoveredBranch(id))
	h.GitLock.Unlock()
	if err != nil {
		return err
	}
	fields["branch"], fields["commit"] = branch, commit
	return h.Deliverer.RemoveTaskWorkspace(ctx, id, root)
}
