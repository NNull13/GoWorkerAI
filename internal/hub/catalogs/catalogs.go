// Package catalogs reads the configuration that a task runs with: the published one
// and the one it is pinned to.
package catalogs

import (
	"context"
	"errors"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Catalogs parses revisions and remembers the last ones.
type Catalogs struct {
	Store storage.Store
	Specs manifest.Adapters
	Memo  Memo
}

// QueuedCatalogs returns the catalog of every revision that a queued task is
// pinned to. It is nil for an unreadable revision, which the attempt that
// claims the task reports.
func (h *Catalogs) QueuedCatalogs(ctx context.Context) (map[string]*workflows.Catalog, error) {
	ids, err := h.Store.QueuedRevisions(ctx)
	if err != nil {
		return nil, err
	}
	catalogs := make(map[string]*workflows.Catalog, len(ids))
	for _, id := range ids {
		revision, err := h.Store.Revision(ctx, id)
		if err != nil {
			return nil, err
		}
		catalogs[id] = nil
		if cat, err := h.Catalog(revision); err == nil {
			catalogs[id] = &cat
		}
	}
	return catalogs, nil
}

// MemoLimit bounds the parsed revisions that are remembered.
const MemoLimit = 8

type catalogEntry struct {
	id  string
	cat workflows.Catalog
}

// Memo holds immutable revision catalogs in insertion order.
type Memo struct {
	mu      sync.Mutex
	Entries []catalogEntry
	Parse   func([]byte, manifest.Adapters) (workflows.Catalog, error)
}

// Catalog parses a revision, once while it is remembered.
func (h *Catalogs) Catalog(revision tasks.Revision) (workflows.Catalog, error) {
	m := &h.Memo
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.Entries {
		if entry.id == revision.ID {
			return entry.cat, nil
		}
	}
	parse := m.Parse
	if parse == nil {
		parse = manifest.Parse
	}
	cat, err := parse(revision.Data, h.Specs)
	if err == nil {
		m.remember(revision.ID, cat)
	}
	return cat, err
}

func (m *Memo) remember(id string, cat workflows.Catalog) {
	for _, entry := range m.Entries {
		if entry.id == id {
			return
		}
	}
	entry := catalogEntry{id, cat}
	if len(m.Entries) < MemoLimit {
		m.Entries = append(m.Entries, entry)
		return
	}
	copy(m.Entries, m.Entries[1:])
	m.Entries[len(m.Entries)-1] = entry
}

// PublishCatalog stores data as the active revision when expected still is the active
// one.
func (h *Catalogs) PublishCatalog(ctx context.Context, expected string, data []byte, cat workflows.Catalog, repins ...storage.Repin) (tasks.Revision, error) {
	// Hold the memo lock across publication so readers of the new revision
	// reuse the catalog already validated by the publish request.
	m := &h.Memo
	m.mu.Lock()
	defer m.mu.Unlock()
	limits := storage.DispatchLimits{Repins: repins,
		MaxSlots:    cat.MaxSlots,
		MaxParallel: make(map[string]int, len(cat.Projects)),
		Triggers:    make(map[string]string, len(cat.Triggers)),
	}
	for id, project := range cat.Projects {
		limits.MaxParallel[id] = project.MaxParallel
	}
	for id, trigger := range cat.Triggers {
		limits.Triggers[id] = trigger.SourceKey()
	}
	revision, err := h.Store.Publish(ctx, expected, data, limits)
	if err == nil {
		m.remember(revision.ID, cat)
	}
	return revision, err
}

// ActiveCatalog returns the published configuration.
func (h *Catalogs) ActiveCatalog(ctx context.Context) (workflows.Catalog, error) {
	revision, err := h.Store.Active(ctx)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return h.Catalog(revision)
}

// TaskRails returns the task's pinned catalog and the stricter of its
// pinned and the active rails.
func (h *Catalogs) TaskRails(ctx context.Context, task tasks.Task) (workflows.Catalog, workflows.Rails, error) {
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	pinned, err := h.Catalog(revision)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	active, err := h.ActiveCatalog(ctx)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	return pinned, workflows.StricterRails(workflows.EffectiveRails(pinned, task.Project, task.Workflow),
		workflows.EffectiveRails(active, task.Project, task.Workflow)), nil
}

// ProjectRoot returns the directory of the task's project in its own revision.
func (h *Catalogs) ProjectRoot(ctx context.Context, task tasks.Task) (string, error) {
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return "", err
	}
	cfg, err := h.Catalog(revision)
	if err != nil {
		return "", err
	}
	project, ok := cfg.Projects[task.Project]
	if !ok {
		return "", errors.New("project absent from task revision")
	}
	return project.Root, nil
}

// PinnedCatalog returns the configuration of a revision by its ID.
func (h *Catalogs) PinnedCatalog(ctx context.Context, id string) (workflows.Catalog, error) {
	revision, err := h.Store.Revision(ctx, id)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return h.Catalog(revision)
}
