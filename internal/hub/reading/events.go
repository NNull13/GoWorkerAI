// Package reading answers what a person looks at: the changes, logs, decisions,
// usage and report of tasks.
package reading

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Reader reads tasks without changing them.
type Reader struct {
	Store      storage.Store
	Workspaces workspaces.Workspace
	Files      statedir.Dir
	Now        func() time.Time
	Feed       *signals.Feed
	Catalogs   *catalogs.Catalogs
	History    *evidence.History
	// Stopping ends when the hub stops, and with it the open event streams.
	Stopping context.Context
}

// Events returns the next page of the audit feed, waiting for matching events if
// requested. A hub that stops ends the wait, so readers do not hold up the daemon.
func (h *Reader) Events(ctx context.Context, after int64, limit int, wait time.Duration, taskID string) ([]storage.FeedEvent, error) {
	if taskID != "" {
		if _, err := h.Store.Get(ctx, taskID); err != nil {
			return nil, err
		}
	}
	if wait <= 0 {
		return h.Store.EventsAfter(ctx, after, limit, taskID)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		// Subscribe before querying so a commit between the query and select
		// cannot leave this request waiting on the next generation.
		changed := h.Feed.Watch(taskID)
		events, err := h.Store.EventsAfter(ctx, after, limit, taskID)
		if err != nil || len(events) != 0 {
			return events, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return events, nil
		case <-h.Stopping.Done():
			return events, nil
		case <-changed:
		}
	}
}
