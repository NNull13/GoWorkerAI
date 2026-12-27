package hub

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// DoctorConfig checks the published projects as the daemon user.
func (h *Hub) DoctorConfig(ctx context.Context) (tasks.Revision, []workspaces.ProjectDoctor, error) {
	revision, err := h.db.Active(ctx)
	if err != nil {
		return tasks.Revision{}, nil, err
	}
	catalog, err := h.Catalog(revision)
	if err != nil {
		return tasks.Revision{}, nil, err
	}
	return revision, workspaces.DoctorProjects(ctx, catalog.Projects), nil
}
