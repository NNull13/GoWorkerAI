package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// gate opens the approval at position index with its risk report.
func (r *TaskRun) gate(ctx context.Context, index int) error {
	h, step := r.Runner, r.workflow.Steps[index]
	snapshot, diff, err := r.Tree.Snapshot(ctx)
	if err != nil {
		return err
	}
	subject := tasks.Subject[workflows.StepEvidence]{Policy: r.policy, Snapshot: snapshot}
	if subject.Evidence, err = r.reviewed(index, snapshot); err != nil {
		return err
	}
	requested, err := h.Store.Events(ctx, r.task.ID, tasks.ApprovalChangesRequested)
	if err != nil {
		return err
	}
	revisions := 0
	for _, event := range requested {
		if event.Step == index {
			revisions++
		}
	}
	report := r.assessRisk(ctx, index, diff, snapshot, revisions)
	if subject.Risk, err = json.Marshal(report); err != nil {
		return err
	}
	value, err := json.Marshal(subject)
	if err != nil {
		return err
	}
	h.Approvals.Gates.RLock()
	defer h.Approvals.Gates.RUnlock()
	err = h.Store.PauseApproval(ctx, r.task.ID, r.task.AttemptID, storage.Gate{
		Hash: evidence.Digest(subject), Subject: value,
		Expires: h.Now().Add(workflows.EffectiveRails(r.Cfg, r.task.Project, r.task.Workflow).Approval.Timeout),
		Session: r.output.SessionToKeep(), MaxRevisions: step.RevisionLimit(),
	})
	if err != nil {
		return err
	}
	h.Approvals.DecideGate(ctx, r.task, report)
	return nil
}

// reviewed returns the evidence that the approval at position index shows. It
// fails when the workspace is not as the last of those steps left it.
func (r *TaskRun) reviewed(index int, snapshot string) ([]workflows.StepEvidence, error) {
	step := r.workflow.Steps[index]
	names := slices.DeleteFunc(slices.Clone(step.Of), func(id string) bool {
		_, i, ok := r.workflow.Step(id)
		return ok && r.workflow.Route(i, r.evidence.Taken) == workflows.RouteSkips
	})
	if last := evidence.LastStep(r.workflow, index, r.evidence); (r.workflow.Decides() || len(names) < len(step.Of)) && last != "" {
		// The step that ran last depends on the paths taken and on what the project leaves out, so the gate cannot
		// always name it, and it can have changed the workspace.
		names = append(slices.DeleteFunc(names, func(id string) bool { return id == last }), last)
	}
	var proof []workflows.StepEvidence
	for _, id := range names {
		item, ok := r.evidence.Latest[id]
		if !ok {
			return nil, fmt.Errorf("approval evidence for step %q is missing", id)
		}
		proof = append(proof, item)
	}
	if len(proof) == 0 || proof[len(proof)-1].Snapshot != snapshot {
		return nil, errors.New("workspace changed after the last reviewed step; submit a new run")
	}
	return r.evidence.ForApproval(r.workflow, proof), nil
}

// assessRisk gathers the facts of the reviewed change and decides the gate
// at position index. revisions counts the changes already requested there.
func (r *TaskRun) assessRisk(ctx context.Context, index int, diff []byte, snapshot string, revisions int) approval.Risk {
	gate := r.workflow.Steps[index]
	policy, rails := r.Runner.Approvals.StrictestGate(ctx, r.task, r.Cfg, gate)
	report := approval.Risk{Policy: policy}
	change := patch.Parse(diff)
	report.Facts = risk.Facts(rails, change)
	in := workflows.RiskInput{Policy: report.Policy, Facts: report.Facts}
	if judgement := approval.JudgementFor(gate, r.evidence); judgement != nil {
		judgement.RiskReasons = risk.Clip(judgement.RiskReasons, approval.MaxJudgeReasonBytes)
		report.Judge, in.Judge = judgement, judgement
	}
	for i := index - 1; i >= 0; i-- {
		if step := r.workflow.Steps[i]; step.Kind == workflows.StepCheck && r.workflow.Route(i, r.evidence.Taken) == workflows.RouteRuns {
			e, ok := r.evidence.Latest[step.ID]
			in.CheckPassed = ok && e.Snapshot == snapshot
			break
		}
	}
	var ran []workflows.Step
	for i, step := range r.workflow.Steps[:index] {
		if r.workflow.Route(i, r.evidence.Taken) == workflows.RouteRuns {
			ran = append(ran, step)
		}
	}
	in.Confined = risk.Confined(r.Cfg, ran, r.task.Inputs, change)
	_, revisable := r.workflow.RevisedStep(index, r.evidence.Taken)
	in.CanRevise = revisable && revisions < gate.RevisionLimit() && !risk.AllDenied(rails, change)
	report.RiskDecision = workflows.DecideRisk(in)
	if report.Outcome != workflows.GateHuman && r.Runner.Switch.AutonomyPaused(ctx) {
		report.Outcome = workflows.GateHuman
		report.Because(workflows.CodeAutonomyPaused, "autonomy is paused")
	}
	return report
}
