package hub

import (
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type executionEvidence struct {
	latest  map[string]workflows.StepEvidence
	ordered []workflows.StepEvidence
	// taken are the paths of the decisions so far. A path never changes.
	taken workflows.Taken
	// asked are the changes that a person requested, oldest first.
	asked []string
	// railed is what the rails sent back, oldest first.
	railed []string
	// round is the coordinator turn rebuilt from its wake and waiting events.
	round coordinatorRound
	// cut is what to tell the agent about the run of the latest step that did not
	// finish. It is empty when there is none.
	cut string
}

func (e *executionEvidence) add(step workflows.StepEvidence) {
	e.cut = ""
	e.latest[step.Step] = step
	e.ordered = append(e.ordered, step)
}

// rework starts the round that the reviewing step at index sent back: the
// target runs again with the review's findings as feedback, and the next
// approval shows only the new round's attempts. It returns nil if the step
// declares no rework.
func (e *executionEvidence) rework(workflow workflows.Workflow, index int) *pendingRevision {
	if index < 0 || index >= len(workflow.Steps) || workflow.Steps[index].Rework == nil {
		return nil
	}
	review := workflow.Steps[index]
	target := review.Rework.Step
	e.ordered = nil
	return &pendingRevision{step: target, feedback: reworkFeedback(e.latest[review.ID].Output),
		named: target == nextGateRevise(workflow, index, e.taken)}
}

// reworkFeedback is the feedback a review round sends back: the handoff's
// findings, or the whole handoff when it has none.
func reworkFeedback(answer string) string {
	if findings := workflows.Findings(answer); strings.TrimSpace(findings) != "" {
		return findings
	}
	return answer
}

// reworkRequest returns the rework round that a completed step's handoff asks
// for, or nil.
func reworkRequest(workflow workflows.Workflow, step workflows.Step, data workflows.StepEvidence) *storage.Rework {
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

// pendingRevision is a reviewer's request for changes that the task has not
// yet answered: the agent step runs again with the feedback in its prompt.
type pendingRevision struct {
	step        string
	feedback    string
	named       bool
	quotaPaused bool
}

// ownsCheckpoint reports whether the revised step continues the session of its
// own checkpoint. A pause for quota keeps a later session instead.
func (p *pendingRevision) ownsCheckpoint() bool { return p != nil && p.named && !p.quotaPaused }

// nextGateRevise returns the revise target of the first approval step at or
// after position from that the task reaches, or "" if it names none. While an
// open decision leaves the gate unknown, it returns a target only when every
// gate that can come first names it.
func nextGateRevise(workflow workflows.Workflow, from int, taken workflows.Taken) string {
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
