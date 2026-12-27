// Package budget holds tasks back once the tokens or the tasks of a day are spent.
package budget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Budgets hands the queued tasks out while the day has room for them.
type Budgets struct {
	Store    storage.Store
	Now      func() time.Time
	Catalogs *catalogs.Catalogs
	// Admission keeps a submission from landing between the budget check of the
	// queued tasks and the claim of one.
	Admission sync.Mutex
	// noted holds the held budgets already audited. Only the dispatcher uses it.
	noted map[string]bool
}

// SpentError reports a daily budget that has no room left.
type SpentError struct {
	limit    workflows.BudgetLimit
	used     int64
	ResumeAt time.Time
	// Step is the workflow position that was about to run.
	Step int
}

func (e *SpentError) Error() string {
	return fmt.Sprintf("budget %s of %s is spent (%d of %d); resumes %s",
		e.limit.Budget, e.limit.Level, e.used, e.limit.Limit, e.ResumeAt.Format(time.RFC3339))
}

// Data is the payload of a budget_exhausted event: scope names the budget
// and level where the rails set it.
func (e *SpentError) Data() json.RawMessage {
	data, _ := json.Marshal(struct {
		Scope    string    `json:"scope"`
		Level    string    `json:"level"`
		Limit    int       `json:"limit"`
		Used     int64     `json:"used"`
		ResumeAt time.Time `json:"resume_at"`
	}{e.limit.Budget, e.limit.Level, e.limit.Limit, e.used, e.ResumeAt.UTC()})
	return data
}

// budgetDay returns the start of the day of now and of the next one, in the
// time zone of the daemon's clock.
func budgetDay(now time.Time) (start, next time.Time) {
	year, month, day := now.Date()
	start = time.Date(year, month, day, 0, 0, 0, 0, now.Location())
	return start, start.AddDate(0, 0, 1)
}

// spentBudget returns the first budget of task without room today in any of
// the catalogs, so both the pinned and the active limits hold. The number of
// tasks only counts against a task that has not started, and a parallel branch
// is part of one that has.
func (h *Budgets) spentBudget(ctx context.Context, task tasks.Task, configs ...workflows.Catalog) (*SpentError, error) {
	start, next := budgetDay(h.Now())
	for _, cat := range configs {
		for _, limit := range workflows.BudgetLimits(cat, task.Project, task.Workflow) {
			if limit.Budget == workflows.BudgetTasksPerDay && (task.Status != tasks.Queued || tasks.IsParallelWorkflow(task.Workflow)) {
				continue
			}
			usage, err := h.Store.DayUsage(ctx, start, limit.Project, limit.Workflow)
			if err != nil {
				return nil, fmt.Errorf("count the day's usage: %w", err)
			}
			used := usage.Tokens
			if limit.Budget == workflows.BudgetTasksPerDay {
				used = usage.Started
			}
			if used >= int64(limit.Limit) {
				return &SpentError{limit: limit, used: used, ResumeAt: next}, nil
			}
		}
	}
	return nil, nil
}

// CheckBudget fails with a SpentError when a running task must not start
// another agent invocation today.
func (h *Budgets) CheckBudget(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step int) error {
	active, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	spent, err := h.spentBudget(ctx, task, pinned, active)
	if err != nil {
		return err
	}
	if spent != nil {
		spent.Step = step
		return spent
	}
	return nil
}

// Claim takes the next task for a free slot, passing over the queued tasks
// that wait for a budget.
func (h *Budgets) Claim(ctx context.Context, retiring []string) (tasks.Task, error) {
	h.Admission.Lock()
	defer h.Admission.Unlock()
	held, err := h.HeldByBudget(ctx)
	if err != nil {
		return tasks.Task{}, fmt.Errorf("check budgets: %w", err)
	}
	return h.Store.Claim(ctx, append(held, retiring...)...)
}

// HeldByBudget lists the queued tasks that wait for a budget, and audits each
// spent budget once a day. The scheduler asks once a second and before every
// claim, so it reads the queue only when some configuration has a daily budget.
func (h *Budgets) HeldByBudget(ctx context.Context) ([]string, error) {
	pinned, err := h.Catalogs.QueuedCatalogs(ctx)
	if err != nil || len(pinned) == 0 {
		return nil, err
	}
	active, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return nil, err
	}
	budgeted := hasDailyBudget(active)
	for _, cat := range pinned {
		budgeted = budgeted || cat != nil && hasDailyBudget(*cat)
	}
	if !budgeted {
		return nil, nil
	}
	queued, err := h.Store.Queued(ctx)
	if err != nil {
		return nil, err
	}
	var held []string
	for _, task := range queued {
		cat, listed := pinned[task.Revision]
		if !listed {
			// Recovery can queue a retry between the two reads. Hold it until
			// the next check, which lists its revision.
			held = append(held, task.ID)
			continue
		}
		if cat == nil {
			continue
		}
		spent, err := h.spentBudget(ctx, task, *cat, active)
		if err != nil {
			return nil, err
		}
		if spent == nil {
			continue
		}
		held = append(held, task.ID)
		key := fmt.Sprint(spent.ResumeAt.Unix(), spent.limit.Budget, spent.limit.Level, spent.limit.Limit)
		if h.noted[key] {
			continue
		}
		if err := h.Store.RecordHubEvent(ctx, tasks.BudgetExhausted, spent.Data()); err != nil {
			return nil, err
		}
		if h.noted == nil {
			h.noted = make(map[string]bool)
		}
		h.noted[key] = true
	}
	return held, nil
}

// hasDailyBudget reports whether cat limits the tokens or the tasks of a day
// anywhere: for every task, a project or a workflow.
func hasDailyBudget(cat workflows.Catalog) bool {
	daily := func(b workflows.BudgetRails) bool { return b.TokensPerDay > 0 || b.TasksPerDay > 0 }
	if daily(cat.Rails.Budgets) {
		return true
	}
	for _, p := range cat.Projects {
		if daily(p.Rails.Budgets) {
			return true
		}
	}
	for _, w := range cat.Workflows {
		if daily(w.Rails.Budgets) {
			return true
		}
	}
	return false
}
