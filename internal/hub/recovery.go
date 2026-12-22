package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

type recoveryWorkspace interface {
	HasChanges(context.Context, string) (bool, error)
	RecoverCommit(context.Context, string, string, string, string) (string, error)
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
		return task, nil, false, fmt.Errorf("%w: task %s is not interrupted", storage.ErrConflict, id)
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

// Recovery reports the retained worktree and recent audit history.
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
	changed, err := ws.HasChanges(ctx, path)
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
		return RecoveryActionResult{}, fmt.Errorf("%w: task %s is already reconciled", storage.ErrConflict, id)
	}
	if action != "discard" && action != "keep" && action != "retry" {
		return RecoveryActionResult{}, fmt.Errorf("%w: unknown recovery action", storage.ErrConflict)
	}
	fields := map[string]string{}
	if action != "retry" {
		rev, err := h.db.Revision(ctx, task.Revision)
		if err != nil {
			return RecoveryActionResult{}, err
		}
		cfg, err := h.catalog(rev)
		if err != nil {
			return RecoveryActionResult{}, err
		}
		project, ok := cfg.Projects[task.Project]
		if !ok {
			return RecoveryActionResult{}, errors.New("project absent from task revision")
		}
		path := filepath.Join(h.stateDir, "workspaces", task.ID)
		if info, statErr := os.Lstat(path); statErr == nil && !info.IsDir() {
			return RecoveryActionResult{}, fmt.Errorf("workspace is not a directory: %s", path)
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return RecoveryActionResult{}, statErr
		}
		if err := h.reconcileWorkspace(ctx, task.ID, project.Root, path, action, fields); err != nil {
			return RecoveryActionResult{}, err
		}
	}
	replacement, err := h.db.Reconcile(ctx, id, action, fields)
	if err == nil {
		h.notify.signal()
	}
	return RecoveryActionResult{Task: replacement, Branch: fields["branch"], Commit: fields["commit"]}, err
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
	branch := "goworker/" + id + "-recovered"
	artifacts := filepath.Join(h.artifactsDir, id)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	commit, err := ws.RecoverCommit(ctx, root, path, artifacts, branch)
	if err != nil {
		return err
	}
	fields["branch"], fields["commit"] = branch, commit
	return h.ws.Remove(ctx, root, path)
}
