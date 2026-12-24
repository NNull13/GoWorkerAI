package hub

import (
	"context"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// Feed broadcasts committed writes to all readers waiting for the next audit event.
// Its zero value is ready to use.
type Feed struct {
	mu      sync.Mutex
	changed chan struct{}
	tasks   map[string]chan struct{}
}

func (f *Feed) watch(taskID string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if taskID != "" {
		if f.tasks == nil {
			f.tasks = make(map[string]chan struct{})
		}
		if f.tasks[taskID] == nil {
			f.tasks[taskID] = make(chan struct{})
		}
		return f.tasks[taskID]
	}
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	return f.changed
}

func (f *Feed) signalTasks(ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for _, id := range ids {
		if id == "" {
			for task, ch := range f.tasks {
				close(ch)
				delete(f.tasks, task)
			}
			continue
		}
		if f.tasks[id] != nil {
			close(f.tasks[id])
			delete(f.tasks, id)
		}
	}
}

func (f *Feed) signal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for id, ch := range f.tasks {
		close(ch)
		delete(f.tasks, id)
	}
}

// Events returns the next page of the audit feed, waiting for matching events if
// requested. A hub that stops ends the wait, so readers do not hold up the daemon.
func (h *Hub) Events(ctx context.Context, after int64, limit int, wait time.Duration, taskID string) ([]storage.FeedEvent, error) {
	if taskID != "" {
		if _, err := h.db.Get(ctx, taskID); err != nil {
			return nil, err
		}
	}
	if wait <= 0 {
		return h.db.EventsAfter(ctx, after, limit, taskID)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		// Subscribe before querying so a commit between the query and select
		// cannot leave this request waiting on the next generation.
		changed := h.feed.watch(taskID)
		events, err := h.db.EventsAfter(ctx, after, limit, taskID)
		if err != nil || len(events) != 0 {
			return events, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return events, nil
		case <-h.stopping.Done():
			return events, nil
		case <-changed:
		}
	}
}
