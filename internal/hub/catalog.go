package hub

import (
	"context"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const catalogMemoLimit = 8

type catalogEntry struct {
	id  string
	cat workflows.Catalog
}

// catalogMemo holds immutable revision catalogs in insertion order.
type catalogMemo struct {
	mu      sync.Mutex
	entries []catalogEntry
	parse   func([]byte, manifest.Adapters) (workflows.Catalog, error)
}

func (h *Hub) catalog(revision tasks.Revision) (workflows.Catalog, error) {
	m := &h.catalogs
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.entries {
		if entry.id == revision.ID {
			return entry.cat, nil
		}
	}
	parse := m.parse
	if parse == nil {
		parse = manifest.Parse
	}
	cat, err := parse(revision.Data, h.specs)
	if err == nil {
		m.remember(revision.ID, cat)
	}
	return cat, err
}

func (m *catalogMemo) remember(id string, cat workflows.Catalog) {
	for _, entry := range m.entries {
		if entry.id == id {
			return
		}
	}
	entry := catalogEntry{id, cat}
	if len(m.entries) < catalogMemoLimit {
		m.entries = append(m.entries, entry)
		return
	}
	copy(m.entries, m.entries[1:])
	m.entries[len(m.entries)-1] = entry
}

func (h *Hub) publishCatalog(ctx context.Context, expected string, data []byte, cat workflows.Catalog) (tasks.Revision, error) {
	// Hold the memo lock across publication so readers of the new revision
	// reuse the catalog already validated by the publish request.
	m := &h.catalogs
	m.mu.Lock()
	defer m.mu.Unlock()
	limits := storage.DispatchLimits{
		MaxSlots:    cat.MaxSlots,
		MaxParallel: make(map[string]int, len(cat.Projects)),
		Triggers:    make(map[string]string, len(cat.Triggers)),
	}
	for id, project := range cat.Projects {
		limits.MaxParallel[id] = project.MaxParallel
	}
	for id, trigger := range cat.Triggers {
		limits.Triggers[id] = trigger.Source
		if trigger.Schedule != nil {
			limits.Triggers[id] = trigger.Source + "/" + trigger.Timezone + "/" + trigger.Cron
		}
		if trigger.GitHub != nil {
			limits.Triggers[id] = trigger.GitHub.SourceKey()
		}
		if trigger.Git != nil {
			limits.Triggers[id] = trigger.Git.SourceKey()
		}
	}
	revision, err := h.db.Publish(ctx, expected, data, limits)
	if err == nil {
		m.remember(revision.ID, cat)
	}
	return revision, err
}

func (h *Hub) activeCatalog(ctx context.Context) (workflows.Catalog, error) {
	revision, err := h.db.Active(ctx)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return h.catalog(revision)
}
