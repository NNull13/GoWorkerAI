package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// complete ends the attempt with status. An attempt cancelled without a
// request to cancel its task ended with the daemon: the task keeps its
// workspace and goes on with the same step when a daemon starts.
func (h *Hub) complete(task tasks.Task, project string, status tasks.Status, cause error, usage ...storage.StepUsage) {
	if status == tasks.Cancelled && errors.Is(cause, context.Canceled) &&
		!errors.Is(h.checkCancellation(context.Background(), task.ID), storage.ErrCancelRequested) {
		h.untilStored(task.ID, func(ctx context.Context) error {
			return h.db.Requeue(ctx, task.ID, task.AttemptID, usage...)
		})
		return
	}
	status, reason, delivery, hold := h.settle(task, project, status, cause)
	if status == tasks.Succeeded {
		delivery = h.holdDelivery(task, project, delivery)
	}
	stored := h.untilStored(task.ID, func(ctx context.Context) error {
		if status == tasks.Interrupted {
			return h.db.Interrupt(ctx, task.ID, task.AttemptID, reason, delivery, hold, usage...)
		}
		return h.db.Finish(ctx, task.ID, task.AttemptID, status, reason, delivery, usage...)
	})
	if stored {
		h.dropWorkspace(task.ID, project, status)
	}
}

// errWorkspaceGone fails a task whose workspace had to be created again after
// some of its steps: the next ones would run without the work of those.
var errWorkspaceGone = errors.New("the workspace of the task is gone, and with it the work of its earlier steps; submit the task again")

// untilStored calls write until it stores the end of an attempt, finds that
// the task moved on, or the hub stops, and reports whether it was stored. An outcome that is lost, as on a full
// disk, would leave the task running and its slot taken until a restart.
func (h *Hub) untilStored(id string, write func(context.Context) error) bool {
	for retried := false; ; retried = true {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		err := write(ctx)
		cancel()
		switch {
		case err == nil && retried:
			log.Printf("finish task %s: stored after retrying", id)
			return true
		case err == nil:
			return true
		case errors.Is(err, storage.ErrConflict), errors.Is(err, storage.ErrNotFound):
			log.Printf("finish task %s: %v", id, err)
			return false
		case !retried:
			log.Printf("finish task %s, retrying: %v", id, err)
		}
		select {
		case <-h.stopping.Done():
			return false
		case <-time.After(h.maintenanceEvery):
		}
	}
}

// settle delivers a succeeding task's workspace, or saves the work of a failed
// one. It returns the final status and reason, and the hold of an
// interruption: a failed delivery or evidence capture of this task holds only its project, while an interruption it was
// given, such as an unverified process termination, holds every project.
func (h *Hub) settle(task tasks.Task, project string, status tasks.Status, cause error) (tasks.Status, string, tasks.Delivery, storage.Hold) {
	workspace := h.files.Workspace(task.ID)
	hold := storage.HoldAll
	if status != tasks.Interrupted {
		hold = storage.HoldProject
	}
	var delivery tasks.Delivery
	if status == tasks.Succeeded {
		var err error
		delivery, err = h.deliver(task, project, workspace)
		switch {
		case errors.Is(err, workspaces.ErrNoChanges):
			cause = workspaces.ErrNoChanges
		case errors.Is(err, storage.ErrCancelRequested):
			status, cause = tasks.Cancelled, err
		case err != nil:
			status, cause = tasks.Interrupted, fmt.Errorf("deliver: %w", err)
		}
	}
	if status == tasks.Failed {
		if err := h.preserveFailedWork(context.Background(), task, project, workspace); err != nil {
			status = tasks.Interrupted
			cause = errors.Join(cause, err)
		}
	}
	reason := ""
	if cause != nil {
		reason = cause.Error()
	}
	return status, reason, delivery, hold
}

func (h *Hub) deliver(task tasks.Task, project, workspace string) (tasks.Delivery, error) {
	artifacts := h.files.TaskArtifacts(task.ID)
	base, err := h.ws.Base(context.Background(), project, workspace, artifacts)
	if err != nil {
		return tasks.Delivery{}, err
	}
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	if err := h.checkCancellation(ctx, task.ID); err != nil {
		return tasks.Delivery{}, err
	}
	branch, commit, err := h.ws.Deliver(ctx, project, workspace, artifacts, base, deliveryBranchPrefix+"/"+task.ID, deliverySubject(task))
	if err != nil {
		return tasks.Delivery{}, err
	}
	return tasks.Delivery{Branch: branch, Commit: commit}, nil
}

// deliverySubject names the work of task in at most 72 characters: by its
// summary, else by its main text. It is the whole commit message, so the
// shared history shows no board or task ID; the events link both ways.
func deliverySubject(task tasks.Task) string {
	var inputs map[string]any
	_ = json.Unmarshal(task.Inputs, &inputs)
	subject := printableLine(tasks.FirstLine(inputs["summary"]))
	if subject == "" {
		_, text := tasks.MainText(inputs)
		subject = printableLine(text)
	}
	if subject == "" {
		subject = task.Workflow + ": task " + task.ID
	}
	if runes := []rune(subject); len(runes) > 72 {
		subject = strings.TrimSpace(string(runes[:72]))
	}
	return subject
}

// printableLine replaces control and bidirectional formatting characters with
// spaces and collapses the spaces. Task text can come from an issue or a
// trigger: escape sequences would repaint the terminals that show the commit,
// bidi marks would reorder what they show, and Git refuses a NUL byte.
func printableLine(text string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, text)), " ")
}

// dropWorkspace removes the workspace of a task whose end is stored, unless it
// was interrupted. Before that, a daemon killed halfway would go on without the
// work. cleanupTerminal retries a removal that fails.
func (h *Hub) dropWorkspace(id, project string, status tasks.Status) {
	if status == tasks.Interrupted || project == "" {
		return
	}
	if err := h.removeWorkspace(context.Background(), project, h.files.Workspace(id)); err != nil {
		log.Printf("remove the workspace of task %s, will retry: %v", id, err)
	}
}

func (h *Hub) removeWorkspace(ctx context.Context, project, path string) error {
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	return h.ws.Remove(ctx, project, path)
}

func (h *Hub) cleanupTerminal(ctx context.Context, workers map[string]string) error {
	dir := h.files.Workspaces()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var removeErr error
	for _, entry := range entries {
		if !entry.IsDir() || workers[entry.Name()] != "" {
			continue
		}
		task, err := h.db.Get(ctx, entry.Name())
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if task.Status.Terminal() && task.Status != tasks.Interrupted {
			root, err := h.projectRoot(ctx, task)
			if err != nil {
				return err
			}
			if task.Status == tasks.Failed {
				if err := h.preserveFailedWork(ctx, task, root, filepath.Join(dir, task.ID)); err != nil {
					removeErr = errors.Join(removeErr, fmt.Errorf("task %s: %w", task.ID, err))
					continue
				}
			}
			if err := h.removeWorkspace(ctx, root, filepath.Join(dir, task.ID)); err != nil {
				removeErr = errors.Join(removeErr, fmt.Errorf("task %s: %w", task.ID, err))
			}
		}
	}
	return removeErr
}

// projectRoot returns the directory of the task's project in its own revision.
func (h *Hub) projectRoot(ctx context.Context, task tasks.Task) (string, error) {
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return "", err
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		return "", err
	}
	project, ok := cfg.Projects[task.Project]
	if !ok {
		return "", errors.New("project absent from task revision")
	}
	return project.Root, nil
}
