package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// SubmitSend resolves and preflights the entire batch before admitting a child.
// The catalog and child count stay stable across the batch. Autonomy is checked
// in each admission transaction so a pause can cut between two children.
func (h *Intake) SubmitSend(ctx context.Context, parent tasks.Task, pinned workflows.Catalog, step workflows.Step, prior map[string]workflows.StepEvidence) ([]string, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	if h.Switch.AutonomyPaused(ctx) {
		return nil, storage.ErrAutonomyPaused
	}
	guarded := guard.Guard{Store: h.Store, Catalogs: h.Catalogs}
	if err := guarded.RequireStep(ctx, parent, pinned, step.ID); err != nil {
		return nil, err
	}
	active, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return nil, err
	}
	destination := cmp.Or(step.Send.Project, parent.Project)
	target := active.Workflows[step.Send.Workflow]
	if !target.AllowsProject(destination) {
		return nil, fmt.Errorf("workflow %q does not run on project %q", step.Send.Workflow, destination)
	}
	inputs, err := step.SendInputs(pinned.TaskWorkflow(parent.Project, parent.Workflow), target, parent.ID, parent.Project, parent.Inputs, prior)
	if err != nil {
		return nil, err
	}
	rails := workflows.StricterRails(workflows.EffectiveRails(pinned, parent.Project, parent.Workflow), workflows.EffectiveRails(active, parent.Project, parent.Workflow))
	limit := rails.Budgets.ChildrenPerObjective
	batch := make([]storage.Request, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	newChildren := 0
	for i, raw := range inputs {
		if len(raw) > storage.MaxTaskInputsBytes {
			return nil, fmt.Errorf("workflow %s item %d: task inputs exceed 128 KiB", target.ID, i+1)
		}
		req := storage.Request{Workflow: target.ID, Project: destination, Inputs: raw, Source: tasks.SourceWorkflow,
			ParentTaskID: parent.ID, ParentAttempt: parent.AttemptID, WaitForChild: step.Send.Waits(), FollowUpLimit: limit}
		req.Inputs, err = workflows.CanonicalInputs(req.Inputs)
		if err != nil {
			return nil, err
		}
		if err := identify(&req); err != nil {
			return nil, err
		}
		if seen[req.Key] {
			continue
		}
		seen[req.Key] = true
		if _, err := h.Store.Existing(ctx, req.Key, req.Signature); errors.Is(err, storage.ErrNotFound) {
			newChildren++
			if err := h.admitRails(ctx, active, req); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		batch = append(batch, req)
	}
	if limit > 0 && newChildren > 0 {
		children, err := h.Store.Children(ctx, parent.ID)
		if err != nil {
			return nil, err
		}
		if len(children)+newChildren > limit {
			return nil, fmt.Errorf("%w: sending %d new tasks exceeds children_per_objective %d (%d already sent)", storage.ErrFollowUpLimit, newChildren, limit, len(children))
		}
	}
	ids := make([]string, 0, len(batch))
	for _, req := range batch {
		child, _, err := h.submit(ctx, req, true)
		if err != nil {
			return nil, err
		}
		ids = append(ids, child.ID)
	}
	return ids, nil
}

// SubmitBranches admits the children of an already started workflow. Their
// inputs, revision and acceptance belong to the parent's attempt.
func (h *Intake) SubmitBranches(ctx context.Context, parent tasks.Task, step workflows.Step, start tasks.BranchStart) ([]string, error) {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	ids := make([]string, 0, len(step.Parallel))
	for _, branch := range step.Parallel {
		launch := start
		launch.Label = cmp.Or(branch.Label, branch.Name)
		req := storage.Request{Workflow: tasks.ParallelWorkflow(parent.Workflow, step.ID, branch.Name, launch.Label), Project: parent.Project, Inputs: parent.Inputs, Acceptance: parent.Acceptance, Source: tasks.SourceWorkflow,
			ParentTaskID: parent.ID, ParentAttempt: parent.AttemptID, WaitForChild: true, Branch: &launch}
		if err := identify(&req); err != nil {
			return nil, err
		}
		req.Key = fmt.Sprintf("branch/%s/%d/%s", parent.ID, start.Through, branch.Name)
		child, err := h.Store.Submit(ctx, parent.Revision, req)
		if err != nil {
			return nil, err
		}
		ids = append(ids, child.ID)
		h.Notify.Signal()
	}
	return ids, nil
}
