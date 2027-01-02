// Package evidence reads what a task left behind: the results of its steps, the
// changes of its workspace and the paths it took.
package evidence

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// History reads the past of a task from its events.
type History struct {
	Store storage.Store
}

// Results is what the steps of a task gave so far, in this round and the ones before.
type Results struct {
	Latest  map[string]workflows.StepEvidence
	Ordered []workflows.StepEvidence
	// Taken are the paths of the decisions so far. A path never changes.
	Taken workflows.Taken
	// Asked are the changes that a person requested, oldest first.
	Asked []string
	// Answers are what the agents asked and were told, oldest first.
	Answers []Answer
	// Railed is what the rails sent back, oldest first.
	Railed []string
	// Round is the coordinator turn rebuilt from its wake and waiting events.
	Round Round
	// Cut is what to tell the agent about the run of the latest step that did not
	// finish. It is empty when there is none.
	Cut string
	// Started is the step whose tool was about to act outside and did not say how it ended.
	Started string
	// StartedWith is the last permission consumed by that step, if it had one.
	StartedWith *Permit
	// Permit is what a person decided about the action that comes next, if it
	// asked. It holds for one try.
	Permit *Permit
	// Pushed are the branches that the pushes of the task made in the remote.
	Pushed []string
}

// Permit is an approved action with the answer of the person.
type Permit struct {
	Action tasks.Action
	Answer tasks.ActionAnswer
	// SourceData is the workflow data before any correction in this series of tries,
	// and SourceTarget what the action changes with it.
	SourceData   json.RawMessage
	SourceTarget *tasks.ActionTarget
	// Retry says that an earlier try of the action began, so it may have acted.
	Retry bool
}

// Data returns what the person approved for this try.
func (p *Permit) Data() json.RawMessage {
	if len(p.Answer.Data) > 0 {
		return p.Answer.Data
	}
	return p.Action.Data
}

// LastStep returns the last step before position index that the task ran, or "".
func LastStep(workflow workflows.Workflow, index int, observed Results) string {
	for i, step := range slices.Backward(workflow.Steps[:index]) {
		if _, ok := observed.Latest[step.ID]; ok && workflow.Route(i, observed.Taken) == workflows.RouteRuns {
			return step.ID
		}
	}
	return ""
}

// ForApproval returns the selected evidence with every earlier run of the same steps.
func (e *Results) ForApproval(workflow workflows.Workflow, selected []workflows.StepEvidence) []workflows.StepEvidence {
	wanted := make(map[string]bool, len(selected))
	for _, item := range selected {
		wanted[item.Step] = true
	}
	counts := make(map[string]int)
	for _, item := range e.Ordered {
		counts[item.Step]++
	}
	retried := false
	for i, step := range workflow.Steps {
		if step.MaxFixAttempts == 0 || counts[step.ID] < 2 {
			continue
		}
		check := workflow.Steps[i+1].ID
		if wanted[step.ID] || wanted[check] {
			wanted[step.ID], wanted[check] = true, true
			retried = true
		}
	}
	if !retried {
		return selected
	}
	var history []workflows.StepEvidence
	for _, item := range e.Ordered {
		if wanted[item.Step] {
			history = append(history, item)
		}
	}
	return history
}

// Add keeps the evidence of a step as its latest one.
func (e *Results) Add(step workflows.StepEvidence) {
	e.Cut = ""
	e.Latest[step.Step] = step
	e.Ordered = append(e.Ordered, step)
}

// Rework starts the round that the reviewing step at index sent back: the
// target runs again with the review's findings as feedback, and the next
// approval shows only the new round's attempts. It returns nil if the step
// declares no rework.
func (e *Results) Rework(workflow workflows.Workflow, index int) *Revision {
	if index < 0 || index >= len(workflow.Steps) || workflow.Steps[index].Rework == nil {
		return nil
	}
	review := workflow.Steps[index]
	target := review.Rework.Step
	e.Ordered = nil
	return &Revision{Step: target, Feedback: ReworkFeedback(e.Latest[review.ID].Output),
		Named: target == NextGateRevise(workflow, index, e.Taken)}
}

// ReworkFeedback is the feedback a review round sends back: the handoff's
// findings, or the whole handoff when it has none.
func ReworkFeedback(answer string) string {
	if findings := workflows.Findings(answer); strings.TrimSpace(findings) != "" {
		return findings
	}
	return answer
}

// ReworkRequest returns the rework round that a completed step's handoff asks
// for, or nil.
func ReworkRequest(workflow workflows.Workflow, step workflows.Step, data workflows.StepEvidence) *storage.Rework {
	if step.Rework == nil || !data.Handoff || !step.Rework.Matches(data.Output) {
		return nil
	}
	_, target, ok := workflow.Step(step.Rework.Step)
	if !ok {
		return nil
	}
	return &storage.Rework{Target: target, StepID: step.ID, TargetID: step.Rework.Step, MaxRounds: step.Rework.MaxRounds,
		Verdict: step.Rework.Equals, Findings: workflows.Findings(data.Output)}
}

// Revision is a reviewer's request for changes that the task has not
// yet answered: the agent step runs again with the feedback in its prompt.
type Revision struct {
	Step        string
	Feedback    string
	Named       bool
	QuotaPaused bool
}

// OwnsCheckpoint reports whether the revised step continues the session of its
// own checkpoint. A pause for quota keeps a later session instead.
func (p *Revision) OwnsCheckpoint() bool { return p != nil && p.Named && !p.QuotaPaused }

// NextGateRevise returns the revise target of the first approval step at or
// after position from that the task reaches, or "" if it names none. While an
// open decision leaves the gate unknown, it returns a target only when every
// gate that can come first names it.
func NextGateRevise(workflow workflows.Workflow, from int, taken workflows.Taken) string {
	target, found := "", false
	for i := from; i < len(workflow.Steps); i++ {
		step, route := workflow.Steps[i], workflow.Route(i, taken)
		if step.Kind != workflows.StepApproval || route == workflows.RouteSkips {
			continue
		}
		if found && step.Revise != target {
			return ""
		}
		target, found = step.Revise, true
		if route == workflows.RouteRuns {
			break
		}
	}
	return target
}
