package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// ErrWorkNotSaved reports that the partial work of a task exists only in its workspace.
var ErrWorkNotSaved = errors.New("preserve failed workspace: unable to save partial work")

// PreserveFailedWork keeps the workspace whenever its patch cannot be safely saved.
// It then returns ErrWorkNotSaved.
func (h *Deliverer) PreserveFailedWork(ctx context.Context, task tasks.Task, project, workspace string) error {
	err := h.saveFailedWork(ctx, task, project, workspace)
	if err != nil {
		return ErrWorkNotSaved
	}
	return nil
}

func (h *Deliverer) saveFailedWork(ctx context.Context, task tasks.Task, project, workspace string) error {
	if _, err := os.Stat(workspace); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	artifacts := h.Files.TaskArtifacts(task.ID)
	base, err := h.Workspaces.Base(ctx, project, workspace, artifacts)
	if err != nil {
		return err
	}
	work := h.Workspaces.Evidence
	if ws, ok := h.Workspaces.(recoverer); ok {
		work = ws.PartialWork
	}
	diff, err := work(ctx, project, workspace, artifacts, base)
	if errors.Is(err, workspaces.ErrTooLarge) || err == nil && patch.OmitsBinary(diff) {
		return h.branchFailedWork(ctx, task, project, workspace, artifacts)
	}
	if err != nil {
		return err
	}
	if len(diff) == 0 {
		return nil
	}
	target := filepath.Join(artifacts, statedir.PartialWork)
	rel, err := h.Files.Relative(target)
	if err != nil {
		return err
	}
	events, err := h.Store.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil {
		return err
	}
	old, readErr := os.ReadFile(target)
	if readErr == nil && bytes.Equal(old, diff) {
		for _, event := range events {
			var data struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(event.Data, &data) == nil && data.Path == rel {
				return nil
			}
		}
	}
	if err := os.MkdirAll(artifacts, 0700); err != nil {
		return err
	}
	if err := statedir.WriteFile(target, diff); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Path string `json:"path"`
	}{rel})
	if err != nil {
		return err
	}
	return h.Store.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.PartialWorkSaved, Data: data})
}

// recoverer is a workspace adapter that keeps the work of a failed task, without
// what a read-only step wrote, as a patch or on a branch.
type recoverer interface {
	PartialWork(ctx context.Context, project, path, artifacts, base string) ([]byte, error)
	RecoverCommit(ctx context.Context, project, path, artifacts, branch string) (name, commit string, err error)
}

// branchFailedWork keeps on a branch the work that a patch cannot hold, such as
// a video.
func (h *Deliverer) branchFailedWork(ctx context.Context, task tasks.Task, project, workspace, artifacts string) error {
	git, ok := h.Workspaces.(recoverer)
	if !ok {
		return errors.New("the workspace cannot keep its content on a branch")
	}
	h.GitLock.Lock()
	branch, commit, err := git.RecoverCommit(ctx, project, workspace, artifacts, RecoveredBranch(task.ID))
	h.GitLock.Unlock()
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{"branch": branch, "commit": commit})
	if err != nil {
		return err
	}
	return h.Store.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.PartialWorkSaved, Data: data})
}

// RecoveredBranch names the branch that keeps the unfinished work of a task.
func RecoveredBranch(id string) string { return BranchPrefix + "/" + id + "-recovered" }
