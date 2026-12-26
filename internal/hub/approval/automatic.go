package approval

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// MaxRiskEventBytes bounds the event of an automatic or forced decision.
const MaxRiskEventBytes = 4 << 10

// Risk is the gate's assessment of a change. It is stored in the
// approval subject, so a person sees why the gate asks for them, and in the
// approval_auto event of an automatic decision.
type Risk struct {
	Policy string `json:"policy"`
	workflows.RiskDecision
	Facts []workflows.RiskFact `json:"facts,omitempty"`
	Judge *workflows.Judgement `json:"judge,omitempty"`
}

// Blocked reports whether a rail blocks the change.
func (r Risk) Blocked() bool {
	return slices.ContainsFunc(r.Facts, func(f workflows.RiskFact) bool { return f.Level == workflows.RiskBlock })
}

// MaxJudgeReasonBytes bounds why a judge asks for a person. It is what the person
// decides on, so it gets more room than the detail of a fact.
const MaxJudgeReasonBytes = 1000

// JudgementFor returns what the gate's judge says. Without a judge, a reviewed
// step that objects still counts, so an undeclared reviewer can stop an
// automatic approval but never grant one.
func JudgementFor(gate workflows.Step, observed evidence.Results) *workflows.Judgement {
	if gate.Judge != "" {
		judgement := workflows.Judgement{}
		if e, ok := observed.Latest[gate.Judge]; ok && e.Handoff {
			judgement = workflows.ReadJudgement(e.Output)
		}
		return &judgement
	}
	for _, id := range gate.Of {
		e, ok := observed.Latest[id]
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

// StrictestGate returns the gate's policy and rails: the stricter of the
// task's pinned configuration and the active one, so a stricter publication
// applies to admitted tasks without failing them. Without a readable active
// configuration the policy is always.
func (h *Approvals) StrictestGate(ctx context.Context, task tasks.Task, pinned workflows.Catalog, gate workflows.Step) (string, workflows.Rails) {
	policy := workflows.GatePolicy(pinned, task.Project, task.Workflow, gate)
	rails := workflows.EffectiveRails(pinned, task.Project, task.Workflow)
	active, err := h.Store.Active(ctx)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	cfg, err := h.Catalogs.Catalog(active)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	w, ok := cfg.FindWorkflow(task.Workflow)
	if !ok || !w.AllowsProject(task.Project) {
		return policy, rails
	}
	rails = workflows.StricterRails(rails, workflows.EffectiveRails(cfg, task.Project, task.Workflow))
	if step, _, ok := w.Step(gate.ID); ok && step.Kind == workflows.StepApproval {
		policy = workflows.StricterPolicy(policy, workflows.GatePolicy(cfg, task.Project, task.Workflow, step))
	}
	return policy, rails
}

// DecideGate carries out an automatic decision on the pending approval of
// task. A decision that fails leaves the approval to a person.
func (h *Approvals) DecideGate(ctx context.Context, task tasks.Task, report Risk) {
	if report.Outcome == workflows.GateHuman {
		return
	}
	h.Switch.Lock.RLock()
	defer h.Switch.Lock.RUnlock()
	if h.Switch.AutonomyPaused(ctx) {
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
			_, err = h.Approve(ctx, approval.ID, approval.Hash, "auto:"+report.Policy)
		case workflows.GateRequestChanges:
			_, err = h.RequestChanges(ctx, approval.ID, approval.Hash, railFeedback(report))
		}
	}
	if err != nil {
		log.Printf("task %s: automatic %s left to a person: %v", task.ID, report.Outcome, err)
	}
}

// recordGateEvent records an approval_auto or approval_forced event of at
// most MaxRiskEventBytes, dropping facts from the end to fit. A forced
// approval passes the person's reason; an automatic one passes "".
func (h *Approvals) recordGateEvent(ctx context.Context, task tasks.Task, kind tasks.EventKind, approvalID string, report Risk, reason string) error {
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
		if len(data) <= MaxRiskEventBytes || len(value.Facts) == 0 {
			return h.Store.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: kind, Step: task.Step, Data: data})
		}
		value.Facts = value.Facts[:len(value.Facts)-1]
	}
}

// railFeedback is the change request the gate sends back for a block.
func railFeedback(report Risk) string {
	return "The hub's rails block this change, so it cannot be approved:\n- " + strings.Join(report.Why, "\n- ") +
		"\nRemove the blocked content and keep the rest of the work."
}
