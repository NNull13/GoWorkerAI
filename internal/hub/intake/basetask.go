package intake

import (
	"context"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type commitWorkspace interface {
	HasCommit(ctx context.Context, project, commit string) (bool, error)
}

// checkBaseTask refuses a request whose base task has no work to start from.
func (h *Intake) checkBaseTask(ctx context.Context, project workflows.Project, req storage.Request) error {
	refuse := func(why string) error {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("base task %s %s", req.BaseTaskID, why)}
	}
	base, err := h.Store.Get(ctx, req.BaseTaskID)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return refuse("does not exist")
	case err != nil:
		return err
	case tasks.IsParallelWorkflow(base.Workflow):
		return refuse("is a parallel branch; build on its parent")
	case base.Project != req.Project:
		return refuse("belongs to another project")
	case base.Status != tasks.Succeeded:
		return refuse(fmt.Sprintf("is %s; only a succeeded task can be built on", base.Status))
	case base.Delivery == nil:
		return refuse("changed no files, so there is nothing to build on")
	}
	ws, ok := h.Workspaces.(commitWorkspace)
	if !ok {
		return errors.New("workspace cannot start from another task")
	}
	exists, err := ws.HasCommit(ctx, project.Root, base.Delivery.Commit)
	if err != nil {
		return err
	}
	if !exists {
		return refuse("delivered commit " + base.Delivery.Commit + ", which the project no longer has")
	}
	return nil
}

// CheckSameMission refuses a base task that does not descend from the same
// first task as the caller. It answers the same for one that does not exist.
func (h *Intake) CheckSameMission(ctx context.Context, caller tasks.Task, baseTask string) error {
	outside := &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("base task %s is not part of this mission", baseTask)}
	base, err := h.Store.Get(ctx, baseTask)
	if errors.Is(err, storage.ErrNotFound) {
		return outside
	}
	if err != nil {
		return err
	}
	want, err := h.missionRoot(ctx, caller)
	if err != nil {
		return err
	}
	got, err := h.missionRoot(ctx, base)
	if err != nil {
		return err
	}
	if got != want {
		return outside
	}
	return nil
}

// missionRoot returns the ID of the first task that task descends from.
func (h *Intake) missionRoot(ctx context.Context, task tasks.Task) (string, error) {
	for task.ParentID != "" {
		var err error
		if task, err = h.Store.Get(ctx, task.ParentID); err != nil {
			return "", err
		}
	}
	return task.ID, nil
}
