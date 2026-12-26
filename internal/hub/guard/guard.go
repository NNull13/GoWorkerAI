// Package guard says whether a task may still run a step: nobody cancelled it
// and the published configuration gives the step what its own revision gave.
package guard

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

// Guard checks a task before each step.
type Guard struct {
	Store    storage.Store
	Catalogs *catalogs.Catalogs
}

// CheckCancellation fails when somebody asked to cancel the task.
func (h *Guard) CheckCancellation(ctx context.Context, id string) error {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if task.Status == tasks.Cancelling {
		return storage.ErrCancelRequested
	}
	return nil
}

// RequireStep refuses to run a step whose authority in the active revision
// differs from the task's own revision, so the task stops for a repin.
func (h *Guard) RequireStep(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) error {
	current, err := h.Store.Get(ctx, task.ID)
	if err != nil {
		return err
	}
	if current.Status == tasks.Cancelling {
		return storage.ErrCancelRequested
	}
	if current.Revision != task.Revision {
		return &ChangedError{step: step}
	}
	return h.checkAuthority(ctx, task, pinned, step)
}

// ContinueStep checks cancellation and authority without switching attempts mid-step.
func (h *Guard) ContinueStep(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) error {
	if err := h.CheckCancellation(ctx, task.ID); err != nil {
		return err
	}
	return h.checkAuthority(ctx, task, pinned, step)
}

func (h *Guard) checkAuthority(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) error {
	ok, err := h.SameStepAuthority(ctx, task, pinned, step)
	if err != nil {
		return err
	}
	if !ok {
		return &ChangedError{step: step}
	}
	return nil
}

// SameStepAuthority reports whether step of task runs with the same authority
// in the active revision as in pinned, the task's own revision.
func (h *Guard) SameStepAuthority(ctx context.Context, task tasks.Task, pinned workflows.Catalog, step string) (bool, error) {
	active, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return false, err
	}
	return authority.SameStep(pinned, active, task.Project, task.Workflow, step), nil
}

// ChangedError stops a task before a step whose authority in the active
// revision differs from the task's own revision.
type ChangedError struct{ step string }

func (e *ChangedError) Error() string {
	return "step " + e.step + " runs with different authority in the active configuration; repin the task to continue"
}
