package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// PreserveFailedWork keeps the workspace whenever its patch cannot be safely saved.
func (h *Deliverer) PreserveFailedWork(ctx context.Context, task tasks.Task, project, workspace string) error {
	err := h.saveFailedWork(ctx, task, project, workspace)
	if err != nil {
		return errors.New("preserve failed workspace: unable to save partial work")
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
	diff, err := h.Workspaces.Evidence(ctx, project, workspace, artifacts, base)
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
