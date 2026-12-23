package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// budgetError reports a daily budget that has no room left.
type budgetError struct {
	limit    workflows.BudgetLimit
	used     int64
	resumeAt time.Time
	// step is the workflow position that was about to run.
	step int
}

func (e *budgetError) Error() string {
	return fmt.Sprintf("budget %s of %s is spent (%d of %d); resumes %s",
		e.limit.Budget, e.limit.Level, e.used, e.limit.Limit, e.resumeAt.Format(time.RFC3339))
}

// data is the payload of a budget_exhausted event: scope names the budget
// and level where the rails set it.
func (e *budgetError) data() json.RawMessage {
	data, _ := json.Marshal(struct {
		Scope    string    `json:"scope"`
		Level    string    `json:"level"`
		Limit    int       `json:"limit"`
		Used     int64     `json:"used"`
		ResumeAt time.Time `json:"resume_at"`
	}{e.limit.Budget, e.limit.Level, e.limit.Limit, e.used, e.resumeAt.UTC()})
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
// tasks only counts against a task that has not started.
func (h *Hub) spentBudget(ctx context.Context, task tasks.Task, catalogs ...workflows.Catalog) (*budgetError, error) {
	start, next := budgetDay(h.now())
	for _, cat := range catalogs {
		for _, limit := range workflows.BudgetLimits(cat, task.Project, task.Workflow) {
			if limit.Budget == workflows.BudgetTasksPerDay && task.Status != tasks.Queued {
				continue
			}
			usage, err := h.db.DayUsage(ctx, start, limit.Project, limit.Workflow)
			if err != nil {
				return nil, fmt.Errorf("count the day's usage: %w", err)
			}
			used := usage.Tokens
			if limit.Budget == workflows.BudgetTasksPerDay {
				used = usage.Started
			}
			if used >= int64(limit.Limit) {
				return &budgetError{limit: limit, used: used, resumeAt: next}, nil
			}
		}
	}
	return nil, nil
}

// checkBudget fails with a budgetError when a running task must not start
// another agent invocation today.
func (h *Hub) checkBudget(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step int) error {
	active, err := h.activeCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	spent, err := h.spentBudget(ctx, task, pinned, active)
	if err != nil {
		return err
	}
	if spent != nil {
		spent.step = step
		return spent
	}
	return nil
}

// claim takes the next task for a free slot, passing over the queued tasks
// that wait for a budget.
func (h *Hub) claim(ctx context.Context, retiring []string) (tasks.Task, error) {
	h.admission.Lock()
	defer h.admission.Unlock()
	held, err := h.heldByBudget(ctx)
	if err != nil {
		return tasks.Task{}, fmt.Errorf("check budgets: %w", err)
	}
	return h.db.Claim(ctx, append(held, retiring...)...)
}

// heldByBudget lists the queued tasks that wait for a budget, and audits each
// spent budget once a day. The scheduler asks once a second and before every
// claim, so it reads the queue only when some configuration has a daily budget.
func (h *Hub) heldByBudget(ctx context.Context) ([]string, error) {
	pinned, err := h.queuedCatalogs(ctx)
	if err != nil || len(pinned) == 0 {
		return nil, err
	}
	active, err := h.activeCatalog(ctx)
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
	queued, err := h.db.Queued(ctx)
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
		key := fmt.Sprint(spent.resumeAt.Unix(), spent.limit.Budget, spent.limit.Level, spent.limit.Limit)
		if h.budgetNoted[key] {
			continue
		}
		if err := h.db.RecordHubEvent(ctx, tasks.BudgetExhausted, spent.data()); err != nil {
			return nil, err
		}
		if h.budgetNoted == nil {
			h.budgetNoted = make(map[string]bool)
		}
		h.budgetNoted[key] = true
	}
	return held, nil
}

// queuedCatalogs returns the catalog of every revision that a queued task is
// pinned to. It is nil for an unreadable revision, which the attempt that
// claims the task reports.
func (h *Hub) queuedCatalogs(ctx context.Context) (map[string]*workflows.Catalog, error) {
	ids, err := h.db.QueuedRevisions(ctx)
	if err != nil {
		return nil, err
	}
	catalogs := make(map[string]*workflows.Catalog, len(ids))
	for _, id := range ids {
		revision, err := h.db.Revision(ctx, id)
		if err != nil {
			return nil, err
		}
		catalogs[id] = nil
		if cat, err := h.catalog(revision); err == nil {
			catalogs[id] = &cat
		}
	}
	return catalogs, nil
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
