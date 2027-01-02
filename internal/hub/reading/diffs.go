package reading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// MaxDiffBytes is the most bytes of a diff that TaskDiff returns. Workspaces
// capture no more than that.
const MaxDiffBytes = 4 << 20

// TaskDiff returns the workspace diff that a step of the task stored: the one
// with the given snapshot, or the latest when snapshot is empty. A diff whose
// content no longer matches its snapshot, because a later round of the step
// replaced it, counts as missing, so the caller never reads another change
// than the one it asked for.
func (h *Reader) TaskDiff(ctx context.Context, id, snapshot string) (client.TaskDiff, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return client.TaskDiff{}, err
	}
	steps, err := h.stepDiffs(ctx, id)
	if err != nil {
		return client.TaskDiff{}, err
	}
	if len(steps) == 0 {
		return client.TaskDiff{}, storage.Describe(storage.ErrNotFound, "task %s has no stored diff", id)
	}
	if snapshot == "" {
		snapshot = steps[len(steps)-1].Snapshot
	}
	for _, step := range slices.Backward(steps) {
		if step.Snapshot != snapshot {
			continue
		}
		patch, err := h.readDiff(id, step.Report)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return client.TaskDiff{}, fmt.Errorf("read the diff of step %q of task %s: %w", step.Step, id, err)
		}
		base, err := h.baseOf(ctx, task)
		if err != nil {
			return client.TaskDiff{}, err
		}
		if evidence.SnapshotOf(base, patch) == snapshot {
			return client.TaskDiff{Step: step.Step, Snapshot: snapshot, Patch: patch}, nil
		}
	}
	return client.TaskDiff{}, fmt.Errorf("the diff of task %s was pruned, replaced or never stored: %w", id, storage.ErrNotFound)
}

// stepDiffs lists the evidence of the task's steps and repairs that stored a
// diff, oldest first.
func (h *Reader) stepDiffs(ctx context.Context, id string) ([]workflows.StepEvidence, error) {
	events, err := h.Store.Events(ctx, id, tasks.StepCompleted, tasks.FixAttemptCompleted)
	if err != nil {
		return nil, err
	}
	var steps []workflows.StepEvidence
	for _, event := range events {
		var step workflows.StepEvidence
		if json.Unmarshal(event.Data, &step) == nil && step.Report != "" {
			steps = append(steps, step)
		}
	}
	return steps, nil
}

// readDiff reads the diff at report.
func (h *Reader) readDiff(id, report string) ([]byte, error) {
	file, size, err := h.openArtifact(id, report)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if size > MaxDiffBytes {
		return nil, fmt.Errorf("the diff has %d bytes, over the limit of %d", size, MaxDiffBytes)
	}
	return io.ReadAll(io.LimitReader(file, MaxDiffBytes))
}

// openArtifact opens the file at rel, a state-relative path that must lead into
// the task's own artifacts, and returns its size.
func (h *Reader) openArtifact(id, rel string) (*os.File, int64, error) {
	path, err := h.Files.Absolute(rel)
	if err != nil {
		return nil, 0, err
	}
	dir, err := filepath.Abs(h.Files.TaskArtifacts(id))
	if err != nil {
		return nil, 0, err
	}
	name, err := filepath.Rel(dir, path)
	if err != nil {
		return nil, 0, err
	}
	return statedir.OpenRegular(dir, name)
}

// baseOf returns the commit the workspace of the task started from.
func (h *Reader) baseOf(ctx context.Context, task tasks.Task) (string, error) {
	root, err := h.Catalogs.ProjectRoot(ctx, task)
	if err != nil {
		return "", err
	}
	return h.Workspaces.Base(ctx, root, h.Files.Workspace(task.ID), h.Files.TaskArtifacts(task.ID))
}
