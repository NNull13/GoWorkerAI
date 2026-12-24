package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// gate opens the approval at position index with its risk report and returns
// the report.
func (h *Hub) gate(ctx context.Context, task tasks.Task, cfg workflows.Catalog, index int, project, workspace, artifacts, base, policy, session string, workflow workflows.Workflow, observed executionEvidence) error {
	step := workflow.Steps[index]
	snapshot, diff, err := workspaceEvidence(ctx, h.ws, project, workspace, artifacts, base)
	if err != nil {
		return err
	}
	subject := tasks.Subject[workflows.StepEvidence]{Policy: policy, Snapshot: snapshot}
	reviewed := slices.DeleteFunc(slices.Clone(step.Of), func(id string) bool {
		_, i, ok := workflow.Step(id)
		return ok && workflow.Route(i, observed.taken) == workflows.RouteSkips
	})
	if last := lastStep(workflow, index, observed); workflow.Decides() && last != "" {
		// The step that ran last depends on the paths taken, so the gate cannot
		// always name it, and it can have changed the workspace.
		reviewed = append(slices.DeleteFunc(reviewed, func(id string) bool { return id == last }), last)
	}
	for _, id := range reviewed {
		item, ok := observed.latest[id]
		if !ok {
			return fmt.Errorf("approval evidence for step %q is missing", id)
		}
		subject.Evidence = append(subject.Evidence, item)
	}
	if len(subject.Evidence) == 0 || subject.Evidence[len(subject.Evidence)-1].Snapshot != snapshot {
		return errors.New("workspace changed after the last reviewed step; submit a new run")
	}
	subject.Evidence = observed.forApproval(workflow, subject.Evidence)
	requested, err := h.db.Events(ctx, task.ID, tasks.ApprovalChangesRequested)
	if err != nil {
		return err
	}
	revisions := 0
	for _, event := range requested {
		if event.Step == index {
			revisions++
		}
	}
	report := h.assessRisk(ctx, task, cfg, workflow, index, diff, snapshot, observed, revisions)
	if subject.Risk, err = json.Marshal(report); err != nil {
		return err
	}
	value, err := json.Marshal(subject)
	if err != nil {
		return err
	}
	h.gates.RLock()
	defer h.gates.RUnlock()
	err = h.db.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{
		Hash: hashJSON(subject), Subject: value,
		Expires: h.now().Add(workflows.EffectiveRails(cfg, task.Project, task.Workflow).Approval.Timeout),
		Session: session, MaxRevisions: step.RevisionLimit(),
	})
	if err != nil {
		return err
	}
	h.decideGate(ctx, task, report)
	return nil
}

// lastStep returns the last step before position index that the task ran, or "".
func lastStep(workflow workflows.Workflow, index int, observed executionEvidence) string {
	for i, step := range slices.Backward(workflow.Steps[:index]) {
		if _, ok := observed.latest[step.ID]; ok && workflow.Route(i, observed.taken) == workflows.RouteRuns {
			return step.ID
		}
	}
	return ""
}

func (e *executionEvidence) forApproval(workflow workflows.Workflow, selected []workflows.StepEvidence) []workflows.StepEvidence {
	wanted := make(map[string]bool, len(selected))
	for _, item := range selected {
		wanted[item.Step] = true
	}
	counts := make(map[string]int)
	for _, item := range e.ordered {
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
	for _, item := range e.ordered {
		if wanted[item.Step] {
			history = append(history, item)
		}
	}
	return history
}

// Decide commits an approval or rejection and returns the decided approval.
// For tasks.RequestChanges, reason carries the feedback.
func (h *Hub) Decide(ctx context.Context, approvalID, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	if decision == tasks.Reject && strings.TrimSpace(reason) == "" {
		return tasks.Approval{}, &Error{Kind: ReasonRequired, Err: errors.New("give a reason to reject an approval")}
	}
	if decision == tasks.Approve {
		return h.approveByPerson(ctx, approvalID, hash, reason)
	}
	if decision == tasks.RequestChanges {
		return h.RequestChanges(ctx, approvalID, hash, reason)
	}
	return h.recordDecision(ctx, approvalID, hash, decision, reason)
}

// RequestChanges ends a pending approval and runs the agent step it reviews
// again with the reviewer's feedback. A new approval follows the revision. It
// fails with RevisionLimit, leaving the approval pending, once the gate allows
// no more revisions.
func (h *Hub) RequestChanges(ctx context.Context, id, hash, feedback string) (tasks.Approval, error) {
	if strings.TrimSpace(feedback) == "" {
		return tasks.Approval{}, &Error{Kind: FeedbackInvalid, Err: errors.New("give feedback to request changes")}
	}
	if len(feedback) > tasks.MaxFeedbackBytes {
		return tasks.Approval{}, &Error{Kind: FeedbackInvalid, Err: fmt.Errorf("feedback is longer than %d bytes", tasks.MaxFeedbackBytes)}
	}
	item, err := h.db.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	if item.Hash != hash {
		return tasks.Approval{}, &Error{Kind: EvidenceChanged, Err: storage.ErrConflict}
	}
	task, err := h.db.Get(ctx, item.TaskID)
	if err != nil {
		return tasks.Approval{}, err
	}
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	workflow := cfg.Workflows[task.Workflow]
	taken, err := h.taken(ctx, task.ID, workflow)
	if err != nil {
		return tasks.Approval{}, err
	}
	step, ok := workflow.RevisedStep(item.Step, taken)
	if !ok {
		return tasks.Approval{}, &Error{Kind: InputInvalid, Err: errors.New("no agent step runs before this approval")}
	}
	approval, err := h.db.RequestChanges(ctx, id, hash, feedback, step)
	switch {
	case errors.Is(err, storage.ErrRevisionLimit):
		return tasks.Approval{}, &Error{Kind: RevisionLimit, Err: err}
	case err == nil:
		h.notify.signal()
	}
	return approval, err
}

// approveByPerson approves for a person. Approving a change that the rails
// block is a forced decision: it needs a written reason and records an
// approval_forced event with the blocking facts.
func (h *Hub) approveByPerson(ctx context.Context, id, hash, reason string) (tasks.Approval, error) {
	item, err := h.db.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	var subject tasks.Subject[workflows.StepEvidence]
	var report riskReport
	if json.Unmarshal(item.Subject, &subject) == nil && len(subject.Risk) > 0 {
		_ = json.Unmarshal(subject.Risk, &report)
	}
	blocked := report.blocked()
	if blocked && strings.TrimSpace(reason) == "" {
		return tasks.Approval{}, &Error{Kind: ReasonRequired, Err: errors.New("the rails block this change; give a reason to force the approval")}
	}
	if blocked {
		if item.Hash != hash || item.State != tasks.Pending {
			return tasks.Approval{}, &Error{Kind: EvidenceChanged, Err: storage.ErrConflict}
		}
		// The audit event precedes the decision it explains.
		forced := riskReport{Policy: report.Policy, RiskDecision: workflows.RiskDecision{Outcome: workflows.GateApprove}, Facts: report.Facts, Judge: report.Judge}
		if err := h.recordGateEvent(ctx, tasks.Task{ID: item.TaskID, Step: item.Step}, tasks.ApprovalForced, id, forced, reason); err != nil {
			return tasks.Approval{}, err
		}
	}
	return h.approve(ctx, id, hash, reason)
}

func (h *Hub) approve(ctx context.Context, id, hash, reason string) (tasks.Approval, error) {
	item, err := h.db.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	if item.Hash != hash {
		return tasks.Approval{}, &Error{Kind: EvidenceChanged, Err: storage.ErrConflict}
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(item.Subject, &subject); err != nil {
		return tasks.Approval{}, err
	}
	task, err := h.db.Get(ctx, item.TaskID)
	if err != nil {
		return tasks.Approval{}, err
	}

	workspace := h.files.Workspace(task.ID)
	artifacts := h.files.TaskArtifacts(task.ID)
	root, err := h.projectRoot(ctx, task)
	if err != nil {
		return tasks.Approval{}, err
	}
	base, baseErr := h.ws.Base(ctx, root, workspace, artifacts)
	snapshotMatches := baseErr == nil && h.checkSnapshot(ctx, root, workspace, artifacts, base, subject.Snapshot)

	// Keep publication out of the policy check and decision transaction.
	// Workspace I/O finishes first, but a changed policy still takes precedence.
	h.policy.Lock()
	defer h.policy.Unlock()
	// Each later step checks its own authority before it runs, so only a
	// change to the gate itself supersedes the approval.
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	pinned, err := h.catalog(revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	steps := pinned.Workflows[task.Workflow].Steps
	if item.Step >= len(steps) {
		return tasks.Approval{}, fmt.Errorf("approval %s is outside its workflow", id)
	}
	ok, err := h.sameStepAuthority(ctx, task, pinned, steps[item.Step].ID)
	if err != nil {
		return tasks.Approval{}, err
	}
	if !ok {
		if err := h.db.Supersede(ctx, id, item.Hash); err != nil {
			return tasks.Approval{}, err
		}
		h.notify.signal()
		return tasks.Approval{}, &Error{Kind: PolicyChanged, Err: errors.New("approval superseded because authority changed")}
	}
	if baseErr != nil {
		return tasks.Approval{}, baseErr
	}
	if !snapshotMatches {
		if err := h.db.Supersede(ctx, id, item.Hash); err != nil {
			return tasks.Approval{}, err
		}
		h.notify.signal()
		return tasks.Approval{}, &Error{Kind: EvidenceChanged, Err: errors.New("approval superseded because workspace evidence changed")}
	}
	return h.recordDecision(ctx, id, hash, tasks.Approve, reason)
}

func (h *Hub) recordDecision(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	approval, err := h.db.Decide(ctx, id, hash, decision, reason)
	if err == nil {
		h.notify.signal()
	}
	return approval, err
}
