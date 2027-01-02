package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// pastRun is what the events of a task say about its earlier attempts.
type pastRun struct {
	hub      *Runner
	workflow workflows.Workflow
	evidence evidence.Results
	// approved is the approved work that no later step can have changed.
	approved *tasks.Subject[workflows.StepEvidence]
	revision *evidence.Revision
}

// restore rebuilds what the earlier attempts of a task left.
func (h *Runner) restore(ctx context.Context, id string, workflow workflows.Workflow) (*pastRun, error) {
	kinds := append([]tasks.EventKind{tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted,
		tasks.ApprovalApproved, tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.ReviewRevise, tasks.EventKind(tasks.Paused), tasks.EventKind(tasks.Ready), tasks.TaskRepinned,
		tasks.StepDecided, tasks.StepSkipped, tasks.ToolStarted, tasks.BranchPushed, tasks.QuestionAnswered}, evidence.RoundKinds...)
	events, err := h.Store.Events(ctx, id, kinds...)
	if err != nil {
		return nil, err
	}
	past := &pastRun{hub: h, workflow: workflow,
		evidence: evidence.Results{Latest: make(map[string]workflows.StepEvidence), Taken: make(workflows.Taken)}}
	for _, event := range events {
		if err := past.observe(ctx, id, event); err != nil {
			return nil, err
		}
	}
	return past, nil
}

// observe applies the next event of the task.
func (p *pastRun) observe(ctx context.Context, id string, event tasks.Event) error {
	switch event.Kind {
	case tasks.CoordinatorWoken, tasks.EventKind(tasks.Waiting):
		p.evidence.Round.Observe(event)
	case tasks.ToolStarted:
		if event.Step < len(p.workflow.Steps) {
			p.evidence.Started = p.workflow.Steps[event.Step].ID
		}
		// A try without a permit goes on from the one before it.
		if p.evidence.Permit != nil {
			p.evidence.StartedWith, p.evidence.Permit = p.evidence.Permit, nil
		}
	case tasks.BranchPushed:
		var push tasks.BranchPush
		if err := json.Unmarshal(event.Data, &push); err != nil {
			return err
		}
		p.evidence.Pushed = append(p.evidence.Pushed, push.Branch)
	case tasks.StepSkipped:
		// Neither a skipped step nor a decision changes the workspace, so an
		// approval before it still holds.
		p.evidence.Cut = ""
	case tasks.StepDecided:
		p.evidence.Cut = ""
		return evidence.KeepPath(p.evidence.Taken, event)
	case tasks.QuestionAnswered:
		answer, err := evidence.ReadAnswer(event)
		if err != nil {
			return err
		}
		p.evidence.Answers = append(p.evidence.Answers, answer)
	case tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted:
		var step workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &step); err != nil {
			return err
		}
		if step.Output != "" && event.Kind != tasks.CheckFailed && event.Step >= 0 && event.Step < len(p.workflow.Steps) {
			kind := p.workflow.Steps[event.Step].Kind
			history := evidence.History{Store: p.hub.Store}
			if err := history.RecoverReply(ctx, id, event, kind, &step); err != nil {
				return err
			}
		}
		p.evidence.Add(step)
		p.evidence.Started, p.evidence.StartedWith, p.evidence.Permit = "", nil, nil
		if _, i, ok := p.workflow.Step(step.Step); !ok || !slices.Contains([]workflows.StepKind{workflows.StepTool, workflows.StepAction, workflows.StepWorkflow}, p.workflow.Steps[i].Kind) {
			// Tool, action and workflow steps leave this workspace alone.
			p.approved = nil
		}
		if event.Kind == tasks.StepCompleted && p.revision != nil && p.revision.Step == step.Step {
			p.revision = nil
		}
	case tasks.ApprovalApproved:
		// The stop cut the approval, not the step that follows it.
		p.evidence.Cut = ""
		return p.approve(ctx, event)
	case tasks.ApprovalChangesRequested:
		p.evidence.Cut = ""
		return p.requestChanges(ctx, event)
	case tasks.ReviewRevise:
		if p.revision = p.evidence.Rework(p.workflow, event.Step); p.revision == nil {
			return fmt.Errorf("review round at step %d has no step to send back", event.Step)
		}
	case tasks.ApprovalSuperseded, tasks.TaskRepinned:
		// A repin moves the task to the active revision on the operator's
		// decision, so an approval pinned to the prior revision no longer gates it.
		p.approved, p.evidence.StartedWith, p.evidence.Permit = nil, nil, nil
	case tasks.EventKind(tasks.Paused):
		reason, err := reasonOf(event)
		if err != nil {
			return err
		}
		// A budget pause starts before an invocation, so a named revision
		// keeps its own checkpoint.
		if p.revision != nil && reason != tasks.PauseBudget {
			p.revision.QuotaPaused = true
		}
	case tasks.EventKind(tasks.Ready):
		reason, err := reasonOf(event)
		if err != nil {
			return err
		}
		switch reason {
		case tasks.ReadyQuotaElapsed, tasks.ReadyLimitSkipped:
			p.evidence.Cut = prompts.ModelFallbackPreamble
		case tasks.ReadyLoginResumed:
			p.evidence.Cut = prompts.LoginPreamble
		case tasks.ReadyAnswered:
			p.evidence.Cut = prompts.AnsweredPreamble
		case tasks.ReadyDaemonStopped:
			p.evidence.Cut = prompts.CutPreamble
		default:
			return nil
		}
		if event.Step < len(p.workflow.Steps) && changesWorkspace(p.workflow.Steps[event.Step]) && p.workflow.Route(event.Step, p.evidence.Taken) != workflows.RouteSkips {
			// The approved work was checked before this step, which may have changed it since.
			p.approved = nil
		}
	}
	return nil
}

// changesWorkspace reports whether a run of the step that was cut can have left
// changes: those of an agent, or a part of what parallel branches bring.
func changesWorkspace(step workflows.Step) bool {
	return step.Kind == workflows.StepAgent || step.Kind == workflows.StepParallel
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
	if subject.Action == nil {
		return nil
	}
	action := subject.Action
	permit := &evidence.Permit{Action: *action, SourceData: action.Data, SourceTarget: action.Target,
		Retry: p.evidence.Started == action.Step || p.evidence.Permit != nil && p.evidence.Permit.Retry}
	if err := json.Unmarshal(event.Data, &permit.Answer); err != nil {
		return err
	}
	// An approval that shows the last attempted data inherits its source, unless it
	// asked because the source changed. Older approvals have the same subject and
	// answer format.
	if started := p.evidence.StartedWith; started != nil && p.evidence.Started == action.Step &&
		action.Why != tasks.AskChanged && bytes.Equal(action.Data, started.Data()) {
		permit.SourceData, permit.SourceTarget = started.SourceData, started.SourceTarget
	}
	p.evidence.Started, p.evidence.StartedWith, p.evidence.Permit = "", nil, permit
	return nil
}

func (p *pastRun) requestChanges(ctx context.Context, event tasks.Event) error {
	row, err := p.approval(ctx, event)
	if err != nil {
		return err
	}
	index, ok := p.workflow.RevisedStep(event.Step, p.evidence.Taken)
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
		p.evidence.Asked = append(p.evidence.Asked, row.Feedback)
	case tasks.ActorAuto:
		p.evidence.Railed = append(p.evidence.Railed, row.Feedback)
	}
	p.evidence.Started, p.evidence.StartedWith, p.evidence.Permit = "", nil, nil
	// The next approval shows the revision's attempts, not the history it replaces.
	p.approved, p.evidence.Ordered = nil, nil
	p.revision = &evidence.Revision{Step: p.workflow.Steps[index].ID, Feedback: row.Feedback, Named: p.workflow.Steps[event.Step].Revise != ""}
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
	return p.hub.Store.Approval(ctx, data.ID)
}

// reasonOf returns the reason that a status event gives.
func reasonOf(event tasks.Event) (string, error) {
	var data struct {
		Reason string `json:"reason"`
	}
	err := json.Unmarshal(event.Data, &data)
	return data.Reason, err
}
