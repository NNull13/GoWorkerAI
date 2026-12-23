package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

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

func (h *Hub) recoveryTask(ctx context.Context, id string) (tasks.Task, []tasks.Event, bool, error) {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, nil, false, err
	}
	if task.Status != tasks.Interrupted {
		return task, nil, false, storage.Describe(storage.ErrConflict, "task %s is not interrupted", id)
	}
	events, err := h.db.Events(ctx, id)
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
func (h *Hub) Recovery(ctx context.Context, id string) (Recovery, error) {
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
		out.Actions = []string{"discard", "keep", "retry"}
	}
	path := filepath.Join(h.stateDir, "workspaces", task.ID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return Recovery{}, err
	}
	if !info.IsDir() {
		return Recovery{}, fmt.Errorf("workspace is not a directory: %s", path)
	}
	ws, ok := h.ws.(recoveryWorkspace)
	if !ok {
		return Recovery{}, errors.New("workspace does not support recovery inspection")
	}
	out.Workspace = path
	var changed bool
	root, err := h.projectRoot(ctx, task)
	if err == nil {
		changed, err = ws.HasChanges(ctx, root, path, filepath.Join(h.artifactsDir, task.ID))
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
func (h *Hub) RecoverAction(ctx context.Context, id, action string) (RecoveryActionResult, error) {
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
		remove = h.saveRetried(context.WithoutCancel(ctx), task)
	} else {
		root, err := h.projectRoot(ctx, task)
		if err != nil {
			return RecoveryActionResult{}, err
		}
		path := filepath.Join(h.stateDir, "workspaces", task.ID)
		if info, statErr := os.Lstat(path); statErr == nil && !info.IsDir() {
			return RecoveryActionResult{}, fmt.Errorf("workspace is not a directory: %s", path)
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return RecoveryActionResult{}, statErr
		}
		if err := h.reconcileWorkspace(ctx, task.ID, root, path, action, fields); err != nil {
			return RecoveryActionResult{}, err
		}
	}
	replacement, err := h.db.Reconcile(ctx, id, action, fields)
	if err == nil {
		h.notify.signal()
		remove()
	}
	return RecoveryActionResult{Task: replacement, Branch: fields["branch"], Commit: fields["commit"]}, err
}

// saveRetried saves the changes of an interrupted task that another one is about
// to replace, as the partial work of a failed task. It returns a function that
// removes the workspace once the replacement exists. A workspace whose changes
// cannot be saved stays.
func (h *Hub) saveRetried(ctx context.Context, task tasks.Task) (remove func()) {
	path := filepath.Join(h.stateDir, "workspaces", task.ID)
	stays := func(err error) { log.Printf("task %s: the workspace of the retried task stays: %v", task.ID, err) }
	root, err := h.projectRoot(ctx, task)
	if err == nil {
		err = h.preserveFailedWork(ctx, task, root, path)
	}
	if err != nil {
		return func() { stays(err) }
	}
	return func() {
		if err := h.removeWorkspace(ctx, root, path); err != nil {
			stays(err)
		}
	}
}

// clearRetriedWorkspaces removes the workspaces that a daemon left when it
// stopped between a retry and their removal.
func (h *Hub) clearRetriedWorkspaces(ctx context.Context) {
	entries, err := os.ReadDir(filepath.Join(h.stateDir, "workspaces"))
	if err != nil {
		return // none was created yet, or the first task reports it
	}
	for _, entry := range entries {
		// A workspace that was still being created has a suffix.
		id, _, _ := strings.Cut(entry.Name(), ".")
		task, _, reconciled, err := h.recoveryTask(ctx, id)
		if err == nil && reconciled {
			h.saveRetried(ctx, task)()
		}
	}
}

// RecoverAction owns recovery before this method takes the Git lock.
func (h *Hub) reconcileWorkspace(ctx context.Context, id, root, path, action string, fields map[string]string) error {
	if action == "discard" {
		return h.removeWorkspace(ctx, root, path)
	}
	ws, ok := h.ws.(recoveryWorkspace)
	if !ok {
		return errors.New("workspace does not support recovery commits")
	}
	artifacts := filepath.Join(h.artifactsDir, id)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	branch, commit, err := ws.RecoverCommit(ctx, root, path, artifacts, "goworker/"+id+"-recovered")
	if err != nil {
		return err
	}
	fields["branch"], fields["commit"] = branch, commit
	return h.ws.Remove(ctx, root, path)
}
