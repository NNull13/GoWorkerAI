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
// spent budget once a day.
func (h *Hub) heldByBudget(ctx context.Context) ([]string, error) {
	queued, err := h.db.Queued(ctx)
	if err != nil || len(queued) == 0 {
		return nil, err
	}
	active, err := h.activeCatalog(ctx)
	if err != nil {
		return nil, err
	}
	// Queued tasks share a few revisions, so each is read once: reading one per
	// task made every claim, and every submission waiting for it, grow with the
	// queue.
	pinnedByRevision := make(map[string]*workflows.Catalog)
	var held []string
	for _, task := range queued {
		pinned, seen := pinnedByRevision[task.Revision]
		if !seen {
			revision, err := h.db.Revision(ctx, task.Revision)
			if err != nil {
				return nil, err
			}
			if cat, err := h.catalog(revision); err == nil {
				pinned = &cat
			}
			pinnedByRevision[task.Revision] = pinned
		}
		if pinned == nil {
			// The attempt that claims it reports the unreadable revision.
			continue
		}
		spent, err := h.spentBudget(ctx, task, *pinned, active)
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
