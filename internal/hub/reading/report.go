package reading

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading/report"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Report builds the audit report of a task and, recursively, the tasks it
// launched. Every task of the tree is read from one snapshot of the store.
func (h *Reader) Report(ctx context.Context, id string) (client.TaskReport, error) {
	tree, err := h.Store.ReportTree(ctx, id, report.Kinds...)
	if err != nil {
		return client.TaskReport{}, err
	}
	return report.Build(tree, func(task tasks.Task, id string) bool {
		// A revision that cannot be read any more says nothing about its steps.
		cat, err := h.Catalogs.PinnedCatalog(ctx, task.Revision)
		if err != nil {
			return false
		}
		workflow, _ := cat.FindWorkflow(task.Workflow)
		step, _, _ := workflow.Step(id)
		return step.GoOn
	}), nil
}
