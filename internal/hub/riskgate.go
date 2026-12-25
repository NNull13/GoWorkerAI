package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxRiskEventBytes bounds the event of an automatic or forced decision.
const maxRiskEventBytes = 4 << 10

// riskReport is the gate's assessment of a change. It is stored in the
// approval subject, so a person sees why the gate asks for them, and in the
// approval_auto event of an automatic decision.
type riskReport struct {
	Policy string `json:"policy"`
	workflows.RiskDecision
	Facts []workflows.RiskFact `json:"facts,omitempty"`
	Judge *workflows.Judgement `json:"judge,omitempty"`
}

// blocked reports whether a rail blocks the change.
func (r riskReport) blocked() bool {
	return slices.ContainsFunc(r.Facts, func(f workflows.RiskFact) bool { return f.Level == workflows.RiskBlock })
}

// maxJudgeReasonBytes bounds why a judge asks for a person. It is what the person
// decides on, so it gets more room than the detail of a fact.
const maxJudgeReasonBytes = 1000

// assessRisk gathers the facts of the reviewed change and decides the gate
// at position index. revisions counts the changes already requested there.
func (r *taskRun) assessRisk(ctx context.Context, index int, diff []byte, snapshot string, revisions int) riskReport {
	gate := r.workflow.Steps[index]
	policy, rails := r.hub.strictestGate(ctx, r.task, r.cfg, gate)
	report := riskReport{Policy: policy}
	change := patch.Parse(diff)
	report.Facts = risk.Facts(rails, change)
	in := workflows.RiskInput{Policy: report.Policy, Facts: report.Facts}
	if judgement := judgementFor(gate, r.evidence); judgement != nil {
		judgement.RiskReasons = risk.Clip(judgement.RiskReasons, maxJudgeReasonBytes)
		report.Judge, in.Judge = judgement, judgement
	}
	for i := index - 1; i >= 0; i-- {
		if step := r.workflow.Steps[i]; step.Kind == workflows.StepCheck && r.workflow.Route(i, r.evidence.taken) == workflows.RouteRuns {
			e, ok := r.evidence.latest[step.ID]
			in.CheckPassed = ok && e.Snapshot == snapshot
			break
		}
	}
	var ran []workflows.Step
	for i, step := range r.workflow.Steps[:index] {
		if r.workflow.Route(i, r.evidence.taken) == workflows.RouteRuns {
			ran = append(ran, step)
		}
	}
	in.Confined = risk.Confined(r.cfg, ran, r.task.Inputs, change)
	_, revisable := r.workflow.RevisedStep(index, r.evidence.taken)
	in.CanRevise = revisable && revisions < gate.RevisionLimit() && !risk.AllDenied(rails, change)
	report.RiskDecision = workflows.DecideRisk(in)
	if report.Outcome != workflows.GateHuman && r.hub.autonomyPaused(ctx) {
		report.Outcome = workflows.GateHuman
		report.Because(workflows.CodeAutonomyPaused, "autonomy is paused")
	}
	return report
}

// judgementFor returns what the gate's judge says. Without a judge, a reviewed
// step that objects still counts, so an undeclared reviewer can stop an
// automatic approval but never grant one.
func judgementFor(gate workflows.Step, observed executionEvidence) *workflows.Judgement {
	if gate.Judge != "" {
		judgement := workflows.Judgement{}
		if e, ok := observed.latest[gate.Judge]; ok && e.Handoff {
			judgement = workflows.ReadJudgement(e.Output)
		}
		return &judgement
	}
	for _, id := range gate.Of {
		e, ok := observed.latest[id]
		if !ok || !e.Handoff {
			continue
		}
		judgement := workflows.ReadJudgement(e.Output)
		if judgement.NeedsHuman || judgement.Verdict != "" && judgement.Verdict != workflows.VerdictApprove {
			return &judgement
		}
	}
	return nil
}

// strictestGate returns the gate's policy and rails: the stricter of the
// task's pinned configuration and the active one, so a stricter publication
// applies to admitted tasks without failing them. Without a readable active
// configuration the policy is always.
func (h *Hub) strictestGate(ctx context.Context, task tasks.Task, pinned workflows.Catalog, gate workflows.Step) (string, workflows.Rails) {
	policy := workflows.GatePolicy(pinned, task.Project, task.Workflow, gate)
	rails := workflows.EffectiveRails(pinned, task.Project, task.Workflow)
	active, err := h.db.Active(ctx)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	cfg, err := h.catalog(active)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	w, ok := cfg.Workflows[task.Workflow]
	if !ok || !w.AllowsProject(task.Project) {
		return policy, rails
	}
	rails = workflows.StricterRails(rails, workflows.EffectiveRails(cfg, task.Project, task.Workflow))
	if step, _, ok := w.Step(gate.ID); ok && step.Kind == workflows.StepApproval {
		policy = workflows.StricterPolicy(policy, workflows.GatePolicy(cfg, task.Project, task.Workflow, step))
	}
	return policy, rails
}

// decideGate carries out an automatic decision on the pending approval of
// task. A decision that fails leaves the approval to a person.
func (h *Hub) decideGate(ctx context.Context, task tasks.Task, report riskReport) {
	if report.Outcome == workflows.GateHuman {
		return
	}
	h.autonomy.RLock()
	defer h.autonomy.RUnlock()
	if h.autonomyPaused(ctx) {
		return
	}
	ctx = tasks.WithActor(ctx, tasks.Actor{Kind: tasks.ActorAuto})
	approval, err := h.pendingApprovalOf(ctx, task.ID)
	if err == nil {
		err = h.recordGateEvent(ctx, task, tasks.ApprovalAuto, approval.ID, report, "")
	}
	if err == nil {
		switch report.Outcome {
		case workflows.GateApprove:
			_, err = h.approve(ctx, approval.ID, approval.Hash, "auto:"+report.Policy)
		case workflows.GateRequestChanges:
			_, err = h.RequestChanges(ctx, approval.ID, approval.Hash, railFeedback(report))
		}
	}
	if err != nil {
		log.Printf("task %s: automatic %s left to a person: %v", task.ID, report.Outcome, err)
	}
}

// PendingApprovals lists the approvals that wait for a person. It waits for the
// automatic decisions being taken, so that nobody is asked about one of them.
func (h *Hub) PendingApprovals(ctx context.Context) ([]tasks.Approval, error) {
	h.gates.Lock()
	defer h.gates.Unlock()
	return h.db.Approvals(ctx)
}

func (h *Hub) pendingApprovalOf(ctx context.Context, taskID string) (tasks.Approval, error) {
	approvals, err := h.db.Approvals(ctx)
	if err != nil {
		return tasks.Approval{}, err
	}
	if i := slices.IndexFunc(approvals, func(a tasks.Approval) bool { return a.TaskID == taskID }); i >= 0 {
		return approvals[i], nil
	}
	return tasks.Approval{}, fmt.Errorf("task %s has no pending approval", taskID)
}

// recordGateEvent records an approval_auto or approval_forced event of at
// most maxRiskEventBytes, dropping facts from the end to fit. A forced
// approval passes the person's reason; an automatic one passes "".
func (h *Hub) recordGateEvent(ctx context.Context, task tasks.Task, kind tasks.EventKind, approvalID string, report riskReport, reason string) error {
	value := struct {
		ApprovalID string               `json:"approval_id,omitempty"`
		Policy     string               `json:"policy"`
		Outcome    string               `json:"outcome"`
		Facts      []string             `json:"facts"`
		Judge      *workflows.Judgement `json:"judge,omitempty"`
		Reason     string               `json:"reason,omitempty"`
	}{ApprovalID: approvalID, Policy: report.Policy, Outcome: report.Outcome, Judge: report.Judge, Reason: risk.Clip(reason, 1<<10)}
	for _, f := range report.Facts {
		value.Facts = append(value.Facts, f.String())
	}
	if value.Facts == nil {
		value.Facts = []string{}
	}
	for {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if len(data) <= maxRiskEventBytes || len(value.Facts) == 0 {
			return h.db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: kind, Step: task.Step, Data: data})
		}
		value.Facts = value.Facts[:len(value.Facts)-1]
	}
}

// railFeedback is the change request the gate sends back for a block.
func railFeedback(report riskReport) string {
	return "The hub's rails block this change, so it cannot be approved:\n- " + strings.Join(report.Why, "\n- ") +
		"\nRemove the blocked content and keep the rest of the work."
}
