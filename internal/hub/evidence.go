package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type executionEvidence struct {
	latest  map[string]workflows.StepEvidence
	ordered []workflows.StepEvidence
	// taken are the paths of the decisions so far. A path never changes.
	taken workflows.Taken
	// round is the coordinator turn rebuilt from its wake and waiting events.
	round coordinatorRound
	// cut says that the daemon stopped during the latest step.
	cut bool
}

func (e *executionEvidence) add(step workflows.StepEvidence) {
	e.cut = false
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

func (h *Hub) restore(ctx context.Context, id string, workflow workflows.Workflow) (executionEvidence, *tasks.Subject[workflows.StepEvidence], *pendingRevision, error) {
	kinds := append([]tasks.EventKind{tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted,
		tasks.ApprovalApproved, tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.ReviewRevise, tasks.EventKind(tasks.Paused), tasks.EventKind(tasks.Ready), tasks.TaskRepinned,
		tasks.StepDecided, tasks.StepSkipped}, coordinatorRestoreKinds...)
	events, err := h.db.Events(ctx, id, kinds...)
	if err != nil {
		return executionEvidence{}, nil, nil, err
	}
	evidence := executionEvidence{latest: make(map[string]workflows.StepEvidence), taken: make(workflows.Taken)}
	var approved *tasks.Subject[workflows.StepEvidence]
	var revision *pendingRevision
	for _, event := range events {
		switch event.Kind {
		case tasks.CoordinatorWoken, tasks.EventKind(tasks.Waiting):
			evidence.round.observe(event)
		case tasks.StepDecided, tasks.StepSkipped:
			// Neither changes the workspace, so an approval before it still holds.
			evidence.cut = false
			if event.Kind == tasks.StepDecided {
				if err := keepPath(evidence.taken, event); err != nil {
					return executionEvidence{}, nil, nil, err
				}
			}
		case tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted:
			var step workflows.StepEvidence
			if err := json.Unmarshal(event.Data, &step); err != nil {
				return executionEvidence{}, nil, nil, err
			}
			evidence.add(step)
			approved = nil
			if event.Kind == tasks.StepCompleted && revision != nil && revision.step == step.Step {
				revision = nil
			}
		case tasks.ApprovalApproved:
			// The stop cut the approval, not the step that follows it.
			evidence.cut = false
			var data struct {
				ID string `json:"approval_id"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return executionEvidence{}, nil, nil, err
			}
			row, err := h.db.Approval(ctx, data.ID)
			if err != nil {
				return executionEvidence{}, nil, nil, err
			}
			if row.State == tasks.Approved {
				var subject tasks.Subject[workflows.StepEvidence]
				if err := json.Unmarshal(row.Subject, &subject); err != nil {
					return executionEvidence{}, nil, nil, err
				}
				approved = &subject
			}
		case tasks.ReviewRevise:
			if revision = evidence.rework(workflow, event.Step); revision == nil {
				return executionEvidence{}, nil, nil, fmt.Errorf("review round at step %d has no step to send back", event.Step)
			}
		case tasks.ApprovalSuperseded, tasks.TaskRepinned:
			// A repin moves the task to the active revision on the operator's
			// decision, so an approval pinned to the prior revision no longer gates it.
			approved = nil
		case tasks.EventKind(tasks.Paused):
			var data struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return executionEvidence{}, nil, nil, err
			}
			// A budget pause starts before an invocation, so a named revision
			// keeps its own checkpoint.
			if revision != nil && data.Reason != tasks.PauseBudget {
				revision.quotaPaused = true
			}
		case tasks.EventKind(tasks.Ready):
			var data struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return executionEvidence{}, nil, nil, err
			}
			if data.Reason != tasks.ReadyDaemonStopped {
				continue
			}
			evidence.cut = true
			if event.Step < len(workflow.Steps) && workflow.Steps[event.Step].Kind == workflows.StepAgent && workflow.Route(event.Step, evidence.taken) != workflows.RouteSkips {
				// The approved work was checked before this step, which may have changed it since.
				approved = nil
			}
		case tasks.ApprovalChangesRequested:
			evidence.cut = false
			var data struct {
				ID string `json:"approval_id"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return executionEvidence{}, nil, nil, err
			}
			row, err := h.db.Approval(ctx, data.ID)
			if err != nil {
				return executionEvidence{}, nil, nil, err
			}
			index, ok := workflow.RevisedStep(event.Step, evidence.taken)
			if !ok || event.Step >= len(workflow.Steps) || row.State != tasks.ChangesRequested {
				return executionEvidence{}, nil, nil, fmt.Errorf("revision request %s has no agent step to run again", data.ID)
			}
			// The next approval shows the revision's attempts, not the history it replaces.
			approved, evidence.ordered = nil, nil
			revision = &pendingRevision{step: workflow.Steps[index].ID, feedback: row.Feedback, named: workflow.Steps[event.Step].Revise != ""}
		}
	}
	return evidence, approved, revision, nil
}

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

func (h *Hub) captureStepEvidence(ctx context.Context, project, workspace, artifacts, base string, data *workflows.StepEvidence) error {
	snapshot, report, err := workspaceEvidence(ctx, h.ws, project, workspace, artifacts, base)
	if err != nil {
		return fmt.Errorf("capture workspace: %w", err)
	}
	logAbs, err := h.files.Absolute(data.Log)
	if err != nil {
		return fmt.Errorf("resolve step log: %w", err)
	}
	reportPath := filepath.Join(filepath.Dir(logAbs), data.Step+".diff")
	if err := statedir.WriteFile(reportPath, report); err != nil {
		return err
	}
	reportRel, err := h.files.Relative(reportPath)
	if err != nil {
		return err
	}
	data.Snapshot, data.Report = snapshot, reportRel
	return nil
}

// workspaceEvidence returns the snapshot hash and the diff of the workspace against base.
func workspaceEvidence(ctx context.Context, ws workspaces.Workspace, project, workspace, artifacts, base string) (string, []byte, error) {
	diff, err := ws.Evidence(ctx, project, workspace, artifacts, base)
	if err != nil {
		return "", nil, err
	}
	return snapshotOf(base, diff), diff, nil
}

// snapshotOf is the digest that binds a diff to the commit it starts from.
func snapshotOf(base string, diff []byte) string {
	return hashJSON([]string{base, string(diff)})
}

func (h *Hub) checkSnapshot(ctx context.Context, project, workspace, artifacts, base, expected string) bool {
	snapshot, _, err := workspaceEvidence(ctx, h.ws, project, workspace, artifacts, base)
	return err == nil && snapshot == expected
}
