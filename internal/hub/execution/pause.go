package execution

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/budget"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func (h *Runner) recordPendingUsage(task tasks.Task, ledger *output.Ledger) {
	rows := ledger.TakePendingUsage()
	if len(rows) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, row := range rows {
		if err := h.Store.RecordStepUsage(ctx, task.ID, task.AttemptID, row); err != nil {
			log.Printf("record step usage for task %s step %s: %v", task.ID, row.StepID, err)
		}
	}
}

// pauseTask pauses the task until the provider limit lifts, or until the
// operator logs in, repins it or chooses a path. It reports false if the pause
// could not be stored, so the caller can fail the task instead.
func (h *Runner) pauseTask(task tasks.Task, ledger *output.Ledger, cause error) bool {
	resumeAt, reason := h.Now().Add(providers.DefaultQuotaPause), tasks.PauseRetryWindow
	notice := ledger.Quota
	var quota *agents.QuotaError
	var spent *budget.SpentError
	switch {
	case errors.As(cause, &spent):
		resumeAt, reason, notice = spent.ResumeAt, tasks.PauseBudget, storage.QuotaNotice{}
	case errors.As(cause, new(*guard.ChangedError)):
		resumeAt, reason, notice = time.Time{}, tasks.PauseConfigChanged, storage.QuotaNotice{}
	case errors.Is(cause, agents.ErrLoginRequired):
		resumeAt, reason = time.Time{}, tasks.PauseLoginRequired
	case errors.As(cause, &quota) && quota.ResumeAt.After(h.Now()):
		resumeAt, reason = quota.ResumeAt, tasks.PauseProviderLimit
	}
	if notice.Reason == "" {
		notice.Reason = reason
	}
	var open *decisionError
	choosing := errors.As(cause, &open)
	if choosing {
		resumeAt, reason, notice = time.Time{}, tasks.PauseDecisionNeeded, storage.QuotaNotice{}
	}
	session := ledger.SessionToKeep()
	// A pause that waits for the operator, or for every model, keeps the
	// session the attempt was given even if no step used it yet.
	if (resumeAt.IsZero() || spent != nil || len(notice.Exhausted) > 0) && session == "" {
		session = ledger.Resume.String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The event explains the pause, so it is there when the pause shows.
	if spent != nil {
		if err := h.Store.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.BudgetExhausted, Step: spent.Step, Data: spent.Data()}); err != nil {
			log.Printf("record spent budget of task %s: %v", task.ID, err)
		}
	}
	pause := func() error {
		if choosing {
			return h.Store.PauseDecision(ctx, task.ID, task.AttemptID, session, open.question)
		}
		return h.Store.PauseTask(ctx, task.ID, task.AttemptID, resumeAt, session, reason, notice)
	}
	if err := pause(); err != nil {
		log.Printf("pause task %s (%s): %v", task.ID, reason, err)
		return false
	}
	log.Printf("task %s paused (%s): %v", task.ID, reason, cause)
	return true
}

// ResumeQuota queues paused tasks whose resume time has come. Only a provider
// limit, a retry window or a spent budget has one. The executor checks each step's authority
// before it runs, so a task whose authority changed while it waited pauses
// again for a repin instead of running with permissions nobody reviewed.
func (h *Runner) ResumeQuota(ctx context.Context) {
	due, err := h.Store.DuePaused(ctx, h.Now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list paused tasks: %v", err)
		}
		return
	}
	for _, task := range due {
		if err := h.Store.ReadyPaused(ctx, task.ID); err != nil {
			if ctx.Err() == nil {
				log.Printf("resume task %s: %v", task.ID, err)
			}
			continue
		}
		h.Notify.Signal()
	}
}
