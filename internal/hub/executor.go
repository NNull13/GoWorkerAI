package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (h *Hub) run(ctx context.Context, task tasks.Task) {
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		h.complete(task, "", executionFailure(err), err)
		return
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		h.complete(task, "", tasks.Failed, err)
		return
	}
	artifacts := h.files.TaskArtifacts(task.ID)
	_, _, cleanupSession, err := h.startAgentSession(task, artifacts, cfg)
	if err != nil {
		h.complete(task, "", tasks.Failed, err)
		return
	}
	defer cleanupSession()
	project := cfg.Projects[task.Project]
	output := &attemptOutput{hub: h, task: task}
	output.resume = parseSessionRef(task.SessionID)
	attempt := taskRun{hub: h, task: task, cfg: cfg, project: project, workflow: cfg.TaskWorkflow(task.Project, task.Workflow), output: output,
		tree: worktree{ws: h.ws, project: project.Root, path: h.files.Workspace(task.ID), artifacts: artifacts}}
	status, err := attempt.execute(ctx)
	if status == tasks.Failed && ctx.Err() != nil {
		// A stop kills what the step ran, such as git, and the error need not
		// name the cancellation. The step goes on when a daemon starts.
		status, err = tasks.Cancelled, fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	switch status {
	case tasks.AwaitingApproval, tasks.Waiting:
		h.recordPendingUsage(task, &output.attemptLedger)
	case tasks.Paused:
		h.recordPendingUsage(task, &output.attemptLedger)
		if !h.pauseTask(task, &output.attemptLedger, err) {
			h.complete(task, project.Root, tasks.Failed, err)
		}
	default:
		h.complete(task, project.Root, status, err, output.takePendingUsage()...)
	}
}

func (h *Hub) recordStepObservation(ctx context.Context, task tasks.Task, kind tasks.EventKind, index int, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return h.db.RecordAgentEvents(ctx, task.ID, task.AttemptID, []tasks.Event{{Kind: kind, Step: index, Data: payload}})
}

func (h *Hub) checkCancellation(ctx context.Context, id string) error {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return err
	}
	if task.Status == tasks.Cancelling {
		return storage.ErrCancelRequested
	}
	return nil
}

// requireStep refuses to run a step whose authority in the active revision
// differs from the task's own revision, so the task stops for a repin.
func (h *Hub) requireStep(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) error {
	if err := h.checkCancellation(ctx, task.ID); err != nil {
		return err
	}
	ok, err := h.sameStepAuthority(ctx, task, pinned, step)
	if err != nil {
		return err
	}
	if !ok {
		return &authorityError{step: step}
	}
	return nil
}

// sameStepAuthority reports whether step of task runs with the same authority
// in the active revision as in pinned, the task's own revision.
func (h *Hub) sameStepAuthority(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) (bool, error) {
	active, err := h.activeCatalog(ctx)
	if err != nil {
		return false, err
	}
	return workflows.SameStepAuthority(pinned, active, task.Project, task.Workflow, step), nil
}

// classifyFailure attributes a quota or login failure of an agent step to its
// provider for the pause. A failure the adapter did not classify runs the
// provider's login probe once; a signed-out answer turns it into a login
// failure that pauses the task instead of failing it.
func (h *Hub) classifyFailure(ctx context.Context, attempt *attemptOutput, provider, model string, err error) error {
	known := errors.Is(err, agents.ErrQuota) || errors.Is(err, agents.ErrLoginRequired)
	probe := h.providerProbes[provider]
	if !known && probe != nil && ctx.Err() == nil && !errors.Is(err, agents.ErrUncertain) {
		probeCtx, cancel := context.WithTimeout(ctx, providerProbeTimeout)
		defer cancel()
		if probe(probeCtx).Auth == agents.AuthSignedOut {
			err = fmt.Errorf("%w: %w", agents.ErrLoginRequired, err)
		}
	}
	switch {
	case errors.Is(err, agents.ErrQuota):
		attempt.quota = storage.QuotaNotice{Provider: provider, Model: model}
	case errors.Is(err, agents.ErrLoginRequired):
		attempt.quota = storage.QuotaNotice{Provider: provider, Reason: tasks.PauseLoginRequired}
	}
	return err
}

func executionFailure(err error) tasks.Status {
	switch {
	case errors.Is(err, agents.ErrUncertain):
		return tasks.Interrupted
	case errors.Is(err, agents.ErrQuota), errors.Is(err, agents.ErrLoginRequired),
		errors.As(err, new(*authorityError)), errors.As(err, new(*budgetError)), errors.As(err, new(*decisionError)):
		return tasks.Paused
	case errors.Is(err, context.Canceled), errors.Is(err, storage.ErrCancelRequested):
		return tasks.Cancelled
	default:
		return tasks.Failed
	}
}
