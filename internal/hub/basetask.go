package hub

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type commitWorkspace interface {
	HasCommit(ctx context.Context, project, commit string) (bool, error)
}

// checkBaseTask refuses a request whose base task has no work to start from.
func (h *Hub) checkBaseTask(ctx context.Context, project workflows.Project, req storage.Request) error {
	refuse := func(why string) error {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("base task %s %s", req.BaseTaskID, why)}
	}
	base, err := h.db.Get(ctx, req.BaseTaskID)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return refuse("does not exist")
	case err != nil:
		return err
	case base.Project != req.Project:
		return refuse("belongs to another project")
	case base.Status != tasks.Succeeded:
		return refuse(fmt.Sprintf("is %s; only a succeeded task can be built on", base.Status))
	case base.Delivery == nil:
		return refuse("changed no files, so there is nothing to build on")
	}
	ws, ok := h.ws.(commitWorkspace)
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

// startCommit returns the commit the workspace of task starts from, empty for
// the tip of the project's branch.
func (h *Hub) startCommit(ctx context.Context, task tasks.Task) (string, error) {
	if task.BaseTaskID == "" {
		return "", nil
	}
	base, err := h.db.Get(ctx, task.BaseTaskID)
	if err != nil {
		return "", err
	}
	if base.Delivery == nil {
		return "", fmt.Errorf("base task %s has no delivered commit", base.ID)
	}
	return base.Delivery.Commit, nil
}

// workStarter opens workspaces that start with changes that someone already made.
type workStarter interface {
	FindWork(ctx context.Context, project, branch, name string) (workspaces.Work, error)
	EnsureWork(ctx context.Context, project, path, branch string, work workspaces.Work) (string, error)
}

// findWork finds the changes that the workspace of a task starts with, if its
// workflow asks for them and the workspace is still to be made.
func (h *Hub) findWork(ctx context.Context, r *taskRun) (workspaces.Work, error) {
	name := r.workflow.WorkName(r.task.Inputs)
	if name == "" {
		return workspaces.Work{}, nil
	}
	if _, err := os.Stat(r.tree.path); err == nil {
		return workspaces.Work{}, nil
	}
	ws, ok := h.ws.(workStarter)
	if !ok {
		return workspaces.Work{}, errors.New("workspace cannot start from a branch or a pull request")
	}
	return ws.FindWork(ctx, r.project.Root, r.project.BaseBranch, name)
}

// checkSameMission refuses a base task that does not descend from the same
// first task as the caller. It answers the same for one that does not exist.
func (h *Hub) checkSameMission(ctx context.Context, caller tasks.Task, baseTask string) error {
	outside := &Error{Kind: InputInvalid, Err: fmt.Errorf("base task %s is not part of this mission", baseTask)}
	base, err := h.db.Get(ctx, baseTask)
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
func (h *Hub) missionRoot(ctx context.Context, task tasks.Task) (string, error) {
	for task.ParentID != "" {
		var err error
		if task, err = h.db.Get(ctx, task.ParentID); err != nil {
			return "", err
		}
	}
	return task.ID, nil
}
