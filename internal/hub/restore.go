package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// pastRun is what the events of a task say about its earlier attempts.
type pastRun struct {
	hub      *Hub
	workflow workflows.Workflow
	evidence executionEvidence
	// approved is the approved work that no later step can have changed.
	approved *tasks.Subject[workflows.StepEvidence]
	revision *pendingRevision
}

// restore rebuilds what the earlier attempts of a task left.
func (h *Hub) restore(ctx context.Context, id string, workflow workflows.Workflow) (*pastRun, error) {
	kinds := append([]tasks.EventKind{tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted,
		tasks.ApprovalApproved, tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.ReviewRevise, tasks.EventKind(tasks.Paused), tasks.EventKind(tasks.Ready), tasks.TaskRepinned,
		tasks.StepDecided, tasks.StepSkipped}, coordinatorRestoreKinds...)
	events, err := h.db.Events(ctx, id, kinds...)
	if err != nil {
		return nil, err
	}
	past := &pastRun{hub: h, workflow: workflow,
		evidence: executionEvidence{latest: make(map[string]workflows.StepEvidence), taken: make(workflows.Taken)}}
	for _, event := range events {
		if err := past.observe(ctx, event); err != nil {
			return nil, err
		}
	}
	return past, nil
}

// observe applies the next event of the task.
func (p *pastRun) observe(ctx context.Context, event tasks.Event) error {
	switch event.Kind {
	case tasks.CoordinatorWoken, tasks.EventKind(tasks.Waiting):
		p.evidence.round.observe(event)
	case tasks.StepSkipped:
		// Neither a skipped step nor a decision changes the workspace, so an
		// approval before it still holds.
		p.evidence.cut = ""
	case tasks.StepDecided:
		p.evidence.cut = ""
		return keepPath(p.evidence.taken, event)
	case tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted:
		var step workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &step); err != nil {
			return err
		}
		p.evidence.add(step)
		p.approved = nil
		if event.Kind == tasks.StepCompleted && p.revision != nil && p.revision.step == step.Step {
			p.revision = nil
		}
	case tasks.ApprovalApproved:
		// The stop cut the approval, not the step that follows it.
		p.evidence.cut = ""
		return p.approve(ctx, event)
	case tasks.ApprovalChangesRequested:
		p.evidence.cut = ""
		return p.requestChanges(ctx, event)
	case tasks.ReviewRevise:
		if p.revision = p.evidence.rework(p.workflow, event.Step); p.revision == nil {
			return fmt.Errorf("review round at step %d has no step to send back", event.Step)
		}
	case tasks.ApprovalSuperseded, tasks.TaskRepinned:
		// A repin moves the task to the active revision on the operator's
		// decision, so an approval pinned to the prior revision no longer gates it.
		p.approved = nil
	case tasks.EventKind(tasks.Paused):
		reason, err := reasonOf(event)
		if err != nil {
			return err
		}
		// A budget pause starts before an invocation, so a named revision
		// keeps its own checkpoint.
		if p.revision != nil && reason != tasks.PauseBudget {
			p.revision.quotaPaused = true
		}
	case tasks.EventKind(tasks.Ready):
		reason, err := reasonOf(event)
		if err != nil {
			return err
		}
		switch reason {
		case tasks.ReadyQuotaElapsed:
			p.evidence.cut = modelFallbackPreamble
		case tasks.ReadyLoginResumed:
			p.evidence.cut = loginPreamble
		case tasks.ReadyDaemonStopped:
			p.evidence.cut = cutPreamble
		default:
			return nil
		}
		if event.Step < len(p.workflow.Steps) && p.workflow.Steps[event.Step].Kind == workflows.StepAgent && p.workflow.Route(event.Step, p.evidence.taken) != workflows.RouteSkips {
			// The approved work was checked before this step, which may have changed it since.
			p.approved = nil
		}
	}
	return nil
}

func (p *pastRun) approve(ctx context.Context, event tasks.Event) error {
	row, err := p.approval(ctx, event)
	if err != nil || row.State != tasks.Approved {
		return err
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(row.Subject, &subject); err != nil {
		return err
	}
	p.approved = &subject
	return nil
}

func (p *pastRun) requestChanges(ctx context.Context, event tasks.Event) error {
	row, err := p.approval(ctx, event)
	if err != nil {
		return err
	}
	index, ok := p.workflow.RevisedStep(event.Step, p.evidence.taken)
	if !ok || event.Step >= len(p.workflow.Steps) || row.State != tasks.ChangesRequested {
		return fmt.Errorf("revision request %s has no agent step to run again", row.ID)
	}
	var by struct {
		Actor tasks.Actor `json:"actor"`
	}
	if err := json.Unmarshal(event.Data, &by); err != nil {
		return err
	}
	switch by.Actor.Kind {
	case tasks.ActorOperator:
		p.evidence.asked = append(p.evidence.asked, row.Feedback)
	case tasks.ActorAuto:
		p.evidence.railed = append(p.evidence.railed, row.Feedback)
	}
	// The next approval shows the revision's attempts, not the history it replaces.
	p.approved, p.evidence.ordered = nil, nil
	p.revision = &pendingRevision{step: p.workflow.Steps[index].ID, feedback: row.Feedback, named: p.workflow.Steps[event.Step].Revise != ""}
	return nil
}

// approval returns the approval that an event names.
func (p *pastRun) approval(ctx context.Context, event tasks.Event) (tasks.Approval, error) {
	var data struct {
		ID string `json:"approval_id"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return tasks.Approval{}, err
	}
	return p.hub.db.Approval(ctx, data.ID)
}

// reasonOf returns the reason that a status event gives.
func reasonOf(event tasks.Event) (string, error) {
	var data struct {
		Reason string `json:"reason"`
	}
	err := json.Unmarshal(event.Data, &data)
	return data.Reason, err
}
