// Package execution runs the steps of one attempt of a task.
package execution

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/actions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/budget"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/coordination"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Runner runs the attempts that the dispatcher claims.
type Runner struct {
	Store       storage.Store
	Workspaces  workspaces.Workspace
	Files       statedir.Dir
	Now         func() time.Time
	NewAgent    agents.Factory
	SocketPath  string
	Probes      map[string]func(context.Context) agents.Connection
	Notify      *signals.Notifier
	Access      *access.Access
	Approvals   *approval.Approvals
	Assigner    *members.Assigner
	Budgets     *budget.Budgets
	Catalogs    *catalogs.Catalogs
	Chooser     *models.Chooser
	Coordinator *coordination.Coordinator
	Intake      *intake.Intake
	Deliverer   *delivery.Deliverer
	Guard       *guard.Guard
	History     *evidence.History
	Monitor     *providers.Monitor
	Recorder    *output.Recorder
	Sessions    *sessions.Sessions
	Actions     *actions.Actions
	Switch      *autonomy.Switch
	CheckSlots  *slots.Pool
	GitLock     *sync.Mutex
	// Caches trims the build cache of a project before its agents work.
	Caches *retention.BuildCaches
}

// Run runs a claimed task until it ends, waits or pauses, and stores how.
func (h *Runner) Run(ctx context.Context, task tasks.Task) {
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		h.Deliverer.Complete(task, "", FailureStatus(err), err)
		return
	}
	cfg, err := h.Catalogs.Catalog(revision)
	if err != nil {
		h.Deliverer.Complete(task, "", tasks.Failed, err)
		return
	}
	artifacts := h.Files.TaskArtifacts(task.ID)
	_, _, cleanupSession, err := h.Sessions.Start(task, artifacts, cfg)
	if err != nil {
		h.Deliverer.Complete(task, "", tasks.Failed, err)
		return
	}
	defer cleanupSession()
	project := cfg.Projects[task.Project]
	out := &output.Attempt{Recorder: h.Recorder, Task: task}
	out.Resume = output.ParseSession(task.SessionID)
	attempt := TaskRun{Runner: h, task: task, Cfg: cfg, project: project, workflow: cfg.TaskWorkflow(task.Project, task.Workflow), output: out,
		Tree: evidence.Worktree{Workspaces: h.Workspaces, Project: project.Root, Path: h.Files.Workspace(task.ID), Artifacts: artifacts}}
	status, err := attempt.execute(ctx)
	if status == tasks.Failed && ctx.Err() != nil {
		// A stop kills what the step ran, such as git, and the error need not
		// name the cancellation. The step goes on when a daemon starts.
		status, err = tasks.Cancelled, fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	switch status {
	case tasks.AwaitingApproval, tasks.Waiting:
		h.recordPendingUsage(task, &out.Ledger)
	case tasks.Paused:
		h.recordPendingUsage(task, &out.Ledger)
		if !h.pauseTask(task, &out.Ledger, err) {
			h.Deliverer.Complete(task, project.Root, tasks.Failed, err)
		}
	default:
		h.Deliverer.Complete(task, project.Root, status, err, out.TakePendingUsage()...)
	}
	out.ReportLoss(h.Deliverer.Stopping, h.Deliverer.RetryEvery)
}

// classifyFailure attributes a quota or login failure of an agent step to its
// provider for the pause. A failure the adapter did not classify runs the
// provider's login probe once; a signed-out answer turns it into a login
// failure that pauses the task instead of failing it.
func (h *Runner) classifyFailure(ctx context.Context, attempt *output.Attempt, provider, model string, err error) error {
	known := errors.Is(err, agents.ErrQuota) || errors.Is(err, agents.ErrLoginRequired)
	probe := h.Probes[provider]
	if !known && probe != nil && ctx.Err() == nil && !errors.Is(err, agents.ErrUncertain) {
		probeCtx, cancel := context.WithTimeout(ctx, providers.ProbeTimeout)
		defer cancel()
		if probe(probeCtx).Auth == agents.AuthSignedOut {
			err = fmt.Errorf("%w: %w", agents.ErrLoginRequired, err)
		}
	}
	switch {
	case errors.Is(err, agents.ErrQuota):
		attempt.Quota = storage.QuotaNotice{Provider: provider, Model: model}
	case errors.Is(err, agents.ErrLoginRequired):
		attempt.Quota = storage.QuotaNotice{Provider: provider, Reason: tasks.PauseLoginRequired}
	}
	return err
}

// FailureStatus returns the status of a task whose attempt ended with err.
func FailureStatus(err error) tasks.Status {
	switch {
	case errors.Is(err, agents.ErrUncertain):
		return tasks.Interrupted
	case errors.Is(err, agents.ErrQuota), errors.Is(err, agents.ErrLoginRequired),
		errors.As(err, new(*guard.ChangedError)), errors.As(err, new(*budget.SpentError)), errors.As(err, new(*decisionError)), errors.As(err, new(*questionError)):
		return tasks.Paused
	case errors.Is(err, context.Canceled), errors.Is(err, storage.ErrCancelRequested):
		return tasks.Cancelled
	default:
		return tasks.Failed
	}
}
