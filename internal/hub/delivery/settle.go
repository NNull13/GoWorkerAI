package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Complete ends the attempt with status. An attempt cancelled without a
// request to cancel its task ended with the daemon: the task keeps its
// workspace and goes on with the same step when a daemon starts.
func (h *Deliverer) Complete(task tasks.Task, project string, status tasks.Status, cause error, usage ...storage.StepUsage) {
	if status == tasks.Cancelled && errors.Is(cause, context.Canceled) &&
		!errors.Is(h.Guard.CheckCancellation(context.Background(), task.ID), storage.ErrCancelRequested) {
		h.untilStored(task.ID, func(ctx context.Context) error {
			return h.Store.Requeue(ctx, task.ID, task.AttemptID, usage...)
		})
		return
	}
	status, reason, delivery, hold := h.Settle(task, project, status, cause)
	if status == tasks.Succeeded {
		delivery = h.HoldDelivery(task, project, delivery)
	}
	stored := h.untilStored(task.ID, func(ctx context.Context) error {
		if status == tasks.Interrupted {
			return h.Store.Interrupt(ctx, task.ID, task.AttemptID, reason, delivery, hold, usage...)
		}
		return h.Store.Finish(ctx, task.ID, task.AttemptID, status, reason, delivery, usage...)
	})
	if stored {
		h.DropWorkspace(task.ID, project, status)
	}
}

// ErrWorkspaceGone fails a task whose workspace had to be created again after
// some of its steps: the next ones would run without the work of those.
var ErrWorkspaceGone = errors.New("the workspace of the task is gone, and with it the work of its earlier steps; submit the task again")

// untilStored calls write until it stores the end of an attempt, finds that
// the task moved on, or the hub stops, and reports whether it was stored. An outcome that is lost, as on a full
// disk, would leave the task running and its slot taken until a restart.
func (h *Deliverer) untilStored(id string, write func(context.Context) error) bool {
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
		case <-h.Stopping.Done():
			return false
		case <-time.After(h.RetryEvery):
		}
	}
}

// Settle delivers a succeeding task's workspace, or saves the work of a failed
// one. It returns the final status and reason, and the hold of an
// interruption: a failed delivery or evidence capture of this task holds only its project, while an interruption it was
// given, such as an unverified process termination, holds every project.
func (h *Deliverer) Settle(task tasks.Task, project string, status tasks.Status, cause error) (tasks.Status, string, tasks.Delivery, storage.Hold) {
	workspace := h.Files.Workspace(task.ID)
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
			if !h.acted(task.ID) {
				cause = workspaces.ErrNoChanges
			}
		case errors.Is(err, storage.ErrCancelRequested):
			status, cause = tasks.Cancelled, err
		case err != nil:
			status, cause = tasks.Interrupted, fmt.Errorf("deliver: %w", err)
		}
	}
	if status == tasks.Failed {
		if err := h.PreserveFailedWork(context.Background(), task, project, workspace); err != nil {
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

// acted reports whether a step of the task used something that acts outside, so
// it did its work even without changing a file.
func (h *Deliverer) acted(id string) bool {
	events, err := h.Store.Events(context.Background(), id, tasks.ToolStarted)
	return err == nil && len(events) > 0
}

// Publish creates the branch with the work of a task that is still running. The
// end of the task finds that branch again.
func (h *Deliverer) Publish(task tasks.Task, project, workspace string) (tasks.Delivery, error) {
	return h.deliver(task, project, workspace)
}

func (h *Deliverer) deliver(task tasks.Task, project, workspace string) (tasks.Delivery, error) {
	artifacts := h.Files.TaskArtifacts(task.ID)
	base, err := h.Workspaces.Base(context.Background(), project, workspace, artifacts)
	if err != nil {
		return tasks.Delivery{}, err
	}
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	if err := h.Guard.CheckCancellation(ctx, task.ID); err != nil {
		return tasks.Delivery{}, err
	}
	branch, commit, err := h.Workspaces.Deliver(ctx, project, workspace, artifacts, base, BranchPrefix+"/"+task.ID, deliverySubject(task))
	if errors.Is(err, workspaces.ErrNoChanges) {
		// A resolution has work to deliver even when it keeps every file as
		// the merge left it.
		branch, commit, err = h.keepResolution(ctx, task, project, base, err)
	}
	if err != nil {
		return tasks.Delivery{}, err
	}
	return tasks.Delivery{Branch: branch, Commit: commit}, nil
}

// keepResolution creates the branch of a resolution that changed nothing. For
// any other task it returns noChanges.
func (h *Deliverer) keepResolution(ctx context.Context, task tasks.Task, project, base string, noChanges error) (name, commit string, err error) {
	resolution, err := h.Resolution(ctx, task)
	if err != nil {
		return "", "", err
	}
	git, ok := h.Workspaces.(integrator)
	if resolution == nil || !ok {
		return "", "", noChanges
	}
	name = BranchPrefix + "/" + task.ID
	return name, base, git.CreateBranch(ctx, project, name, base)
}

// DropWorkspace removes the workspace of a task whose end is stored, unless it
// was interrupted. Before that, a daemon killed halfway would go on without the
// work. CleanupTerminal retries a removal that fails.
func (h *Deliverer) DropWorkspace(id, project string, status tasks.Status) {
	if status == tasks.Interrupted || project == "" {
		return
	}
	if err := h.RemoveTaskWorkspace(context.Background(), id, project); err != nil {
		log.Printf("remove the workspace of task %s, will retry: %v", id, err)
	}
}

// RemoveTaskWorkspace removes the workspace of a task that does not go on, and
// what its parallel branches left in the project. The workspace goes last:
// while it is there, a removal is tried again.
func (h *Deliverer) RemoveTaskWorkspace(ctx context.Context, id, project string) error {
	if err := h.dropJoinedBranches(ctx, id, project); err != nil {
		return err
	}
	if err := h.DropSnapshots(ctx, id, project, true); err != nil {
		return err
	}
	return h.RemoveWorkspace(ctx, project, h.Files.Workspace(id))
}

// dropJoinedBranches deletes the Git branches of the parallel branches of a task
// that succeeded, whose own branch has their work. After any other end they
// stay. One that a person moved or checked out stays too.
func (h *Deliverer) dropJoinedBranches(ctx context.Context, id, project string) error {
	git, ok := h.Workspaces.(integrator)
	if !ok {
		return nil
	}
	task, err := h.Store.Get(ctx, id)
	if err != nil || task.Status != tasks.Succeeded {
		return err
	}
	children, err := h.Store.Children(ctx, id)
	if err != nil {
		return err
	}
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	for _, childID := range children {
		child, err := h.Store.Get(ctx, childID)
		if err != nil {
			return err
		}
		if !tasks.IsParallelWorkflow(child.Workflow) || child.Status != tasks.Succeeded || child.Delivery == nil || child.Delivery.Branch == "" {
			continue
		}
		if err := git.DeleteBranch(ctx, project, child.Delivery.Branch, child.Delivery.Commit); err != nil {
			log.Printf("task %s: the joined branch %s stays: %v", id, child.Delivery.Branch, err)
		}
	}
	return nil
}

// snapshotKeeper is a workspace adapter that keeps what parallel branches start from.
type snapshotKeeper interface {
	DropSnapshot(ctx context.Context, project, ref string) error
}

// DropSnapshots deletes the refs that keep the start of the parallel branches of
// a task: those of the steps that are finished, which nothing joins again, and
// when the task ended also the others.
func (h *Deliverer) DropSnapshots(ctx context.Context, id, project string, ended bool) error {
	keeper, ok := h.Workspaces.(snapshotKeeper)
	if !ok {
		return nil
	}
	events, err := h.Store.Events(ctx, id, tasks.WorkflowSending, tasks.StepCompleted)
	if err != nil {
		return err
	}
	var refs []string
	open := make(map[int]string)
	for _, event := range events {
		if event.Kind == tasks.StepCompleted {
			if ref := open[event.Step]; ref != "" {
				refs = append(refs, ref)
				delete(open, event.Step)
			}
			continue
		}
		var start tasks.BranchStart
		if err := json.Unmarshal(event.Data, &start); err != nil {
			return fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
		if start.Ref != "" {
			open[event.Step] = start.Ref
		}
	}
	if ended {
		refs = slices.AppendSeq(refs, maps.Values(open))
	}
	if len(refs) == 0 {
		return nil
	}
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	var failures []error
	for _, ref := range refs {
		failures = append(failures, keeper.DropSnapshot(ctx, project, ref))
	}
	return errors.Join(failures...)
}

// RemoveWorkspace removes a workspace, one Git operation at a time.
func (h *Deliverer) RemoveWorkspace(ctx context.Context, project, path string) error {
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	return h.Workspaces.Remove(ctx, project, path)
}

// CleanupTerminal removes the workspaces that finished tasks left, except those of
// workers that are still ending.
func (h *Deliverer) CleanupTerminal(ctx context.Context, workers map[string]string) error {
	dir := h.Files.Workspaces()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var removeErr error
	for _, entry := range entries {
		// A daemon that died while it created a workspace leaves TASK.new.
		id, _, _ := strings.Cut(entry.Name(), ".")
		if !entry.IsDir() || workers[id] != "" {
			continue
		}
		task, err := h.Store.Get(ctx, id)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if task.Status.Terminal() && task.Status != tasks.Interrupted {
			root, err := h.Catalogs.ProjectRoot(ctx, task)
			if err != nil {
				return err
			}
			if task.Status == tasks.Failed {
				if err := h.PreserveFailedWork(ctx, task, root, filepath.Join(dir, task.ID)); err != nil {
					removeErr = errors.Join(removeErr, fmt.Errorf("task %s: %w", task.ID, err))
					continue
				}
			}
			if err := h.RemoveTaskWorkspace(ctx, task.ID, root); err != nil {
				removeErr = errors.Join(removeErr, fmt.Errorf("task %s: %w", task.ID, err))
			}
		}
	}
	return removeErr
}
