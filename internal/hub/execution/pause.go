package execution

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/budget"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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
// operator logs in, repins it, chooses a path or answers a question. It reports false if the pause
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
		resumeAt, reason, notice = time.Time{}, tasks.PauseConfigChanged, storage.QuotaNotice{AttemptRevision: task.Revision}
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
	var asked *questionError
	if errors.As(cause, &asked) {
		resumeAt, reason, notice = time.Time{}, tasks.PauseAnswerNeeded, storage.QuotaNotice{}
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
		if asked != nil {
			question, err := json.Marshal(asked.question)
			if err != nil {
				return err
			}
			return h.Store.PauseQuestion(ctx, task.ID, task.AttemptID, session, question)
		}
		if reason == tasks.PauseConfigChanged {
			// If a publication moved the task, the limits this attempt hit stay closed.
			windows, err := h.Monitor.QuotaWindows(ctx, h.Now())
			if err != nil {
				log.Printf("list the limits of task %s: %v", task.ID, err)
			}
			notice.Skip = storedQuotas(windows)
		}
		if reason != tasks.PauseProviderLimit && reason != tasks.PauseRetryWindow {
			return h.Store.PauseTask(ctx, task.ID, task.AttemptID, resumeAt, session, reason, notice)
		}
		for {
			if err := h.planLimit(ctx, task, &notice, resumeAt, reason); err != nil {
				log.Printf("check the limit of task %s against its configuration: %v", task.ID, err)
			}
			err := h.Store.PauseTask(ctx, task.ID, task.AttemptID, resumeAt, session, reason, notice)
			// A publication moved the task after the check, which runs again.
			if errors.Is(err, storage.ErrRepinStale) {
				continue
			}
			// The pause that would have told the other tasks is not stored.
			if err == nil && len(notice.Skip) > 0 && len(notice.Exhausted) == 0 && notice.Provider != "" {
				h.Monitor.MarkQuota(notice.Provider, notice.Model, &agents.QuotaError{ResumeAt: resumeAt})
			}
			return err
		}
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

// CheckQuotaRecovery checks for early renewals, and for members that can take over
// from one without quota, without changing the timed resume path.
func (h *Runner) CheckQuotaRecovery(ctx context.Context) {
	h.handOver(ctx)
	released, _, err := h.Monitor.RecoverQuota(ctx, "")
	if released {
		h.Notify.Signal()
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("check provider quota recovery: %v", err)
	}
}

// handOver queues the tasks that wait for the limit of a member while another one
// can take the step over. It counts on each member once in a pass, and a task
// that finds the member busy when it runs waits for its limit again.
func (h *Runner) handOver(ctx context.Context) {
	waits, err := h.Store.QuotaWaits(ctx, h.Now(), "")
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list the tasks that wait for a limit: %v", err)
		}
		return
	}
	if len(waits) == 0 {
		return
	}
	windows, err := h.Monitor.QuotaWindows(ctx, h.Now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("list the limits of the providers: %v", err)
		}
		return
	}
	expected := make(map[string]bool)
	for _, wait := range waits {
		member, err := h.relief(ctx, wait.Task, windows, expected)
		if err == nil && member != "" {
			expected[member] = true
			// The other tasks still have to know of the limit that this pause tells.
			if err = h.Monitor.KeepQuotas(ctx); err == nil {
				err = h.Store.ReadyPaused(ctx, wait.Task)
			}
			h.Notify.Signal()
		}
		// Someone can cancel or move the task meanwhile.
		if err != nil && ctx.Err() == nil && !errors.Is(err, storage.ErrConflict) {
			log.Printf("find who can go on with task %s: %v", wait.Task, err)
		}
	}
}

// relief returns a member that can take over the step of a paused task, except
// those in expected, or "" if the task has to wait.
func (h *Runner) relief(ctx context.Context, id string, windows map[providers.QuotaKey]providers.QuotaWindow, expected map[string]bool) (string, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	cfg, err := h.catalogOf(ctx, task.Revision)
	if err != nil {
		return "", err
	}
	workflow := cfg.TaskWorkflow(task.Project, task.Workflow)
	index := agentStep(workflow, task.Step)
	// Reading what the task did costs more, and most waits have nobody free.
	if index < 0 || workflow.Steps[index].Role == "" || !members.CanRun(cfg, workflow.Steps[index].Role, windows) {
		return "", nil
	}
	past, err := h.restore(ctx, id, workflow)
	if err != nil {
		return "", err
	}
	run := TaskRun{Runner: h, task: task, Cfg: cfg, workflow: workflow, evidence: past.evidence}
	if err := run.models.Restore(ctx, h.Store, task); err != nil {
		return "", err
	}
	if run.members, err = h.Assigner.NewRun(ctx, task, cfg, workflow, past.evidence.Taken, &run.models); err != nil {
		return "", err
	}
	if err := run.loadBranch(ctx); err != nil {
		return "", err
	}
	if err := run.inherit(ctx); err != nil {
		return "", err
	}
	free, _ := run.members.Relief(ctx, workflow.Steps[index], index)
	for _, candidate := range free {
		if !expected[candidate.Name] {
			return candidate.Name, nil
		}
	}
	return "", nil
}

// agentStep returns the position of the agent step that a task at position index
// runs: that one, or the one that repairs the work when its check fails. It is
// negative if there is none.
func agentStep(workflow workflows.Workflow, index int) int {
	if index < len(workflow.Steps) && workflow.Steps[index].Kind == workflows.StepCheck && index > 0 && workflow.Steps[index-1].MaxFixAttempts > 0 && workflow.Steps[index-1].In == workflow.Steps[index].In {
		index--
	}
	if index >= len(workflow.Steps) || workflow.Steps[index].Kind != workflows.StepAgent {
		return -1
	}
	return index
}

// PlanQuotaMove says whether next can run the current step of a task now, and
// which limits stay closed for it. It considers only choices execution can
// actually assign. closeSpent adds the limits that only the caller knows.
func (h *Runner) PlanQuotaMove(ctx context.Context, move *storage.Repin, next workflows.Catalog, taken workflows.Taken, closeSpent func(map[providers.QuotaKey]providers.QuotaWindow, int, string) error) error {
	task := move.Task
	workflow := next.TaskWorkflow(task.Project, task.Workflow)
	index := agentStep(workflow, task.Step)
	if index < 0 {
		move.Wake = true
		return nil
	}
	step := workflow.Steps[index]
	var chosen models.Run
	if err := chosen.Restore(ctx, h.Store, task); err != nil {
		return err
	}
	run, err := h.Assigner.NewRun(ctx, task, next, workflow, taken, &chosen)
	if err != nil {
		return err
	}
	profiles := []string{step.Profile}
	if step.Role != "" {
		candidates, candidateErr := run.Candidates(step, index)
		if candidateErr != nil {
			return nil
		}
		profiles = nil
		for _, candidate := range candidates {
			profiles = append(profiles, next.Team[candidate.Name].Profile)
		}
	}
	excluded := ""
	if step.CrossProvider {
		excluded, err = run.EditorAdapter(index)
		if err != nil {
			return nil
		}
	}
	now := h.Now()
	windows, err := h.Monitor.QuotaWindows(ctx, now)
	if err != nil {
		return err
	}
	chosen.MergeQuotas(windows, now)
	if err := closeSpent(windows, index, run.Assigned[index]); err != nil {
		return err
	}
	for _, id := range profiles {
		for _, choice := range next.Profiles[id].Choices() {
			if choice.Adapter == excluded {
				continue
			}
			if providers.QuotaFor(windows, choice.Adapter, choice.Model).End.IsZero() {
				move.Wake = true
			}
		}
	}
	move.Quotas = append(move.Quotas, storedQuotas(windows)...)
	return nil
}

func storedQuotas(windows map[providers.QuotaKey]providers.QuotaWindow) []storage.ProviderQuota {
	var quotas []storage.ProviderQuota
	for key, window := range windows {
		quotas = append(quotas, storage.ProviderQuota{Provider: key.Adapter, Model: key.Model, RenewsAt: window.End, Reason: window.Reason})
	}
	return quotas
}

// CloseChoices closes until a time the choices of a step that a pause found all
// spent. member is who runs a step that names a role.
func CloseChoices(windows map[providers.QuotaKey]providers.QuotaWindow, cfg workflows.Catalog, step workflows.Step, member string, exhausted []string, until time.Time, reason string) {
	id := step.Profile
	if step.Role != "" {
		id = cfg.Team[member].Profile
	}
	profile := cfg.Profiles[id]
	for _, choice := range profile.Choices() {
		key := providers.QuotaKey{Adapter: choice.Adapter, Model: choice.Model}
		if slices.Contains(exhausted, models.ChoiceName(profile, choice)) && until.After(windows[key].End) {
			windows[key] = providers.QuotaWindow{End: until, Reason: reason}
		}
	}
}

// planLimit checks a limit against the revision that the task has now. A
// publication may have moved it while the attempt ran on attempt.Revision: it
// then goes on at once if that revision has another choice with quota. It fills
// in notice the revision it read and the limits to keep closed.
func (h *Runner) planLimit(ctx context.Context, attempt tasks.Task, notice *storage.QuotaNotice, until time.Time, reason string) error {
	notice.Revision, notice.Skip = "", nil
	task, err := h.Store.Get(ctx, attempt.ID)
	if err != nil {
		return err
	}
	if task.Revision == attempt.Revision {
		notice.Revision = task.Revision
		return nil
	}
	ran, err := h.catalogOf(ctx, attempt.Revision)
	if err != nil {
		return err
	}
	next, err := h.catalogOf(ctx, task.Revision)
	if err != nil {
		return err
	}
	taken, err := h.History.Taken(ctx, task.ID, next.TaskWorkflow(task.Project, task.Workflow))
	if err != nil {
		return err
	}
	move := storage.Repin{Task: task}
	err = h.PlanQuotaMove(ctx, &move, next, taken, func(windows map[providers.QuotaKey]providers.QuotaWindow, index int, member string) error {
		steps := ran.TaskWorkflow(task.Project, task.Workflow).Steps
		if len(notice.Exhausted) > 0 {
			if index < len(steps) {
				CloseChoices(windows, ran, steps[index], member, notice.Exhausted, until, reason)
			}
		} else if key := (providers.QuotaKey{Adapter: notice.Provider, Model: notice.Model}); until.After(windows[key].End) {
			windows[key] = providers.QuotaWindow{End: until, Reason: reason}
		}
		return nil
	})
	if err != nil {
		return err
	}
	notice.Revision = task.Revision
	if move.Wake {
		notice.Skip = move.Quotas
	}
	return nil
}

func (h *Runner) catalogOf(ctx context.Context, id string) (workflows.Catalog, error) {
	revision, err := h.Store.Revision(ctx, id)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return h.Catalogs.Catalog(revision)
}
