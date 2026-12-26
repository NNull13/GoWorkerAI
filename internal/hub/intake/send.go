package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// SentItem is one task of the batch of a workflow step.
type SentItem struct {
	Key    string          `json:"key"`
	Inputs json.RawMessage `json:"inputs"`
}

// ResolveSend decides the tasks that a workflow step sends, with the active
// configuration, and checks the policy and the limits of all of them. The caller
// records the batch before it admits any, so that a run that was cut goes on
// with the same one.
func (h *Intake) ResolveSend(ctx context.Context, parent tasks.Task, pinned workflows.Catalog, step workflows.Step, prior map[string]workflows.StepEvidence) (tasks.SendBatch, []SentItem, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	none := tasks.SendBatch{}
	if h.Switch.AutonomyPaused(ctx) {
		return none, nil, storage.ErrAutonomyPaused
	}
	guarded := guard.Guard{Store: h.Store, Catalogs: h.Catalogs}
	if err := guarded.RequireStep(ctx, parent, pinned, step.ID); err != nil {
		return none, nil, err
	}
	revision, err := h.Store.Active(ctx)
	if err != nil {
		return none, nil, err
	}
	active, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return none, nil, err
	}
	batch := tasks.SendBatch{Step: step.ID, Workflow: step.Send.Workflow, Project: cmp.Or(step.Send.Project, parent.Project), Revision: revision.ID, Wait: step.Send.Waits()}
	target := active.Workflows[batch.Workflow]
	if !target.AllowsProject(batch.Project) {
		return none, nil, fmt.Errorf("workflow %q does not run on project %q", batch.Workflow, batch.Project)
	}
	inputs, err := step.SendInputs(pinned.TaskWorkflow(parent.Project, parent.Workflow), target, parent.ID, parent.Project, parent.Inputs, prior)
	if err != nil {
		return none, nil, err
	}
	items := make([]SentItem, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	added := 0
	for i, raw := range inputs {
		if len(raw) > storage.MaxTaskInputsBytes {
			return none, nil, fmt.Errorf("workflow %s item %d: task inputs exceed 128 KiB", target.ID, i+1)
		}
		req, err := sendRequest(parent, batch, raw)
		if err != nil {
			return none, nil, err
		}
		if seen[req.Key] {
			continue
		}
		seen[req.Key] = true
		items = append(items, SentItem{Key: req.Key, Inputs: req.Inputs})
		child, err := h.Store.Existing(ctx, req.Key, req.Signature)
		if errors.Is(err, storage.ErrNotFound) {
			added++
			err = h.admitRails(ctx, active, req)
		} else if err == nil {
			err = ownChild(parent, child)
		}
		if err != nil {
			return none, nil, err
		}
	}
	rails := workflows.StricterRails(workflows.EffectiveRails(pinned, parent.Project, parent.Workflow), workflows.EffectiveRails(active, parent.Project, parent.Workflow))
	if limit := rails.Budgets.ChildrenPerObjective; limit > 0 && added > 0 {
		launched, err := h.launched(ctx, parent.ID)
		if err != nil {
			return none, nil, err
		}
		if launched+added > limit {
			return none, nil, fmt.Errorf("%w: sending %d new tasks exceeds children_per_objective %d (%d already sent)", storage.ErrFollowUpLimit, added, limit, launched)
		}
	}
	return batch, items, nil
}

// SubmitSend admits a recorded batch at the revision that it was resolved with,
// whatever is active now. A batch that was cut finds the tasks it already has.
// Autonomy is checked in each admission, so a pause can cut between two tasks.
func (h *Intake) SubmitSend(ctx context.Context, parent tasks.Task, batch tasks.SendBatch, items []SentItem) ([]string, error) {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	ids := make([]string, 0, len(items))
	for _, item := range items {
		req, err := sendRequest(parent, batch, item.Inputs)
		if err != nil {
			return nil, err
		}
		if req.Key != item.Key {
			return nil, fmt.Errorf("the recorded batch of step %s does not match its keys", batch.Step)
		}
		id, err := h.admitChild(ctx, parent, batch.Revision, req)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// sendRequest is the admission of one task of a batch.
func sendRequest(parent tasks.Task, batch tasks.SendBatch, inputs json.RawMessage) (storage.Request, error) {
	canonical, err := workflows.CanonicalInputs(inputs)
	if err != nil {
		return storage.Request{}, err
	}
	req := storage.Request{Workflow: batch.Workflow, Project: batch.Project, Inputs: canonical, Source: tasks.SourceWorkflow,
		ParentTaskID: parent.ID, ParentAttempt: parent.AttemptID, WaitForChild: batch.Wait, HoldStart: true}
	return req, identify(&req)
}

// admitChild admits a task of a workflow step, or finds the one that an earlier
// run of the step admitted.
func (h *Intake) admitChild(ctx context.Context, parent tasks.Task, revision string, req storage.Request) (string, error) {
	child, err := h.Store.Submit(ctx, revision, req)
	if err == nil {
		err = ownChild(parent, child)
	}
	if err != nil {
		return "", err
	}
	h.Notify.Signal()
	return child.ID, nil
}

// ownChild refuses a task that has the key of a child but another parent.
func ownChild(parent, child tasks.Task) error {
	if child.ParentID == parent.ID {
		return nil
	}
	return storage.Describe(storage.ErrConflict, "task %s has the request key of a child of %s and is not one", child.ID, parent.ID)
}

// launched counts the children of a task that are not a part of it.
func (h *Intake) launched(ctx context.Context, id string) (int, error) {
	children, err := h.Store.Children(ctx, id)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, id := range children {
		child, err := h.Store.Get(ctx, id)
		if err != nil {
			return 0, err
		}
		if !tasks.IsParallelWorkflow(child.Workflow) {
			count++
		}
	}
	return count, nil
}

// branchKeys starts the request keys of parallel branches.
const branchKeys = "parallel/"

// SubmitBranches admits the children of an already started workflow. Their
// inputs, revision and acceptance are those of the parent. The key has the round
// and the branch, so a batch that was cut finds the children it already has.
func (h *Intake) SubmitBranches(ctx context.Context, parent tasks.Task, step workflows.Step, start tasks.BranchStart) ([]string, error) {
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	ids := make([]string, 0, len(step.Parallel))
	for _, branch := range step.Parallel {
		req := storage.Request{Workflow: tasks.ParallelWorkflow(parent.Workflow, step.ID, branch.Name, cmp.Or(branch.Label, branch.Name)), Project: parent.Project, Inputs: parent.Inputs, Acceptance: parent.Acceptance, Source: tasks.SourceWorkflow,
			ParentTaskID: parent.ID, ParentAttempt: parent.AttemptID, WaitForChild: true, Branch: &start}
		if err := identify(&req); err != nil {
			return nil, err
		}
		req.Key = fmt.Sprintf(branchKeys+"%s/%d/%s", parent.ID, start.Through, branch.Name)
		id, err := h.admitChild(ctx, parent, parent.Revision, req)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
