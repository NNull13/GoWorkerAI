package reading

import (
	"context"
	"log"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading/report"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// TeamWork reports what each member did in the tasks that ended within the last
// days (default 30, at most 90).
func (h *Reader) TeamWork(ctx context.Context, days int) (client.TeamWork, error) {
	if days <= 0 {
		days = defaultWorkDays
	}
	days = min(days, maxUsageDays)
	ended, err := h.Store.WorkSince(ctx, h.Now().AddDate(0, 0, -days), report.WorkKinds...)
	if err != nil {
		return client.TeamWork{}, err
	}
	out := client.TeamWork{Days: days, Work: []client.MemberWork{}}
	pinned := map[string]workflows.Catalog{}
	for _, task := range ended {
		cat, ok := pinned[task.Revision]
		if !ok {
			// A configuration that this version cannot read hides its own tasks and no others.
			if cat, err = h.Catalogs.PinnedCatalog(ctx, task.Revision); err != nil {
				log.Printf("team work: leave out the tasks of revision %s: %v", task.Revision, err)
			}
			pinned[task.Revision] = cat
		}
		if !tasks.IsParallelWorkflow(task.Workflow) {
			out.Work = append(out.Work, report.Work(task, cat.Workflows[task.Workflow])...)
		}
	}
	return out, ctx.Err()
}
