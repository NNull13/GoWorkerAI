package reading

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading/report"
)

// Report builds the audit report of a task and, recursively, the tasks it
// launched. Every task of the tree is read from one snapshot of the store.
func (h *Reader) Report(ctx context.Context, id string) (client.TaskReport, error) {
	tree, err := h.Store.ReportTree(ctx, id, report.Kinds...)
	if err != nil {
		return client.TaskReport{}, err
	}
	return report.Build(tree), nil
}
