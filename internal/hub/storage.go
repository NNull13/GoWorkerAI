package hub

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// StorageStats summarizes what the tasks keep in the state directory.
func (h *Hub) StorageStats(ctx context.Context) (retention.Stats, error) {
	return h.pruner.Stats(ctx)
}

// Prune removes the old files and events of finished tasks.
func (h *Hub) Prune(ctx context.Context, opts retention.Options) (retention.Result, error) {
	if err := opts.Validate(); err != nil {
		return retention.Result{}, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	return h.pruner.Prune(ctx, opts)
}

func (h *Hub) retentionLimits(ctx context.Context) (workflows.Retention, error) {
	cat, err := h.ActiveCatalog(ctx)
	return cat.Retention, err
}
