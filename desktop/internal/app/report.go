package app

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// TaskReport returns the daemon's audit report of a task and the tasks it
// launched, unchanged: the report is already bounded and documented.
func (b *ClientBackend) TaskReport(ctx context.Context, id string) (client.TaskReport, error) {
	report, err := b.api.TaskReport(ctx, id)
	if err != nil {
		return client.TaskReport{}, b.mapError(err)
	}
	return report, nil
}
