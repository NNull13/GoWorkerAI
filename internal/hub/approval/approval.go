// Package approval takes the decisions that a task waits for, of a person or of
// the rails, and binds each one to the evidence it was taken on.
package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Approvals decides the gates and the open decisions of tasks.
type Approvals struct {
	Store      storage.Store
	Workspaces workspaces.Workspace
	Files      statedir.Dir
	Notify     *signals.Notifier
	Catalogs   *catalogs.Catalogs
	Guard      *guard.Guard
	Switch     *autonomy.Switch
	History    *evidence.History
	PolicyLock *sync.Mutex
	// Gates is read-locked while a gate opens and takes its automatic decision.
	Gates sync.RWMutex
}

// Decide commits an approval or rejection and returns the decided approval.
// For tasks.RequestChanges, reason carries the feedback.
func (h *Approvals) Decide(ctx context.Context, approvalID, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	if decision == tasks.Reject && strings.TrimSpace(reason) == "" {
		return tasks.Approval{}, &fault.Error{Kind: fault.ReasonRequired, Err: errors.New("give a reason to reject an approval")}
	}
	if decision == tasks.Approve {
		return h.approveByPerson(ctx, approvalID, hash, reason, tasks.ActionAnswer{})
	}
	if decision == tasks.RequestChanges {
		return h.RequestChanges(ctx, approvalID, hash, reason)
	}
	return h.recordDecision(ctx, approvalID, hash, decision, reason)
}

// AnswerAction decides about the action of an approval for a person: do it, with
// corrected data if they give some, go on without it, or count it as done.
func (h *Approvals) AnswerAction(ctx context.Context, id, hash, reason string, answer tasks.ActionAnswer) (tasks.Approval, error) {
	return h.approveByPerson(ctx, id, hash, reason, answer)
}

// RequestChanges ends a pending approval and runs the agent step it reviews
// again with the reviewer's feedback. A new approval follows the revision. It
// fails with RevisionLimit, leaving the approval pending, once the gate allows
// no more revisions.
func (h *Approvals) RequestChanges(ctx context.Context, id, hash, feedback string) (tasks.Approval, error) {
	if strings.TrimSpace(feedback) == "" {
		return tasks.Approval{}, &fault.Error{Kind: fault.FeedbackInvalid, Err: errors.New("give feedback to request changes")}
	}
	if len(feedback) > tasks.MaxFeedbackBytes {
		return tasks.Approval{}, &fault.Error{Kind: fault.FeedbackInvalid, Err: fmt.Errorf("feedback is longer than %d bytes", tasks.MaxFeedbackBytes)}
	}
	item, err := h.Store.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	if item.Hash != hash {
		return tasks.Approval{}, &fault.Error{Kind: fault.EvidenceChanged, Err: storage.ErrConflict}
	}
	task, err := h.Store.Get(ctx, item.TaskID)
	if err != nil {
		return tasks.Approval{}, err
	}
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	cfg, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	workflow := cfg.TaskWorkflow(task.Project, task.Workflow)
	taken, err := h.History.Taken(ctx, task.ID, workflow)
	if err != nil {
		return tasks.Approval{}, err
	}
	step, ok := workflow.RevisedStep(item.Step, taken)
	if !ok {
		return tasks.Approval{}, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("no agent step runs before this approval")}
	}
	approval, err := h.Store.RequestChanges(ctx, id, hash, feedback, step)
	switch {
	case errors.Is(err, storage.ErrRevisionLimit):
		return tasks.Approval{}, &fault.Error{Kind: fault.RevisionLimit, Err: err}
	case err == nil:
		h.Notify.Signal()
	}
	return approval, err
}

// approveByPerson approves for a person. Approving a change that the rails
// block is a forced decision: it needs a written reason and records an
// approval_forced event with the blocking facts.
func (h *Approvals) approveByPerson(ctx context.Context, id, hash, reason string, answer tasks.ActionAnswer) (tasks.Approval, error) {
	item, err := h.Store.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	var subject tasks.Subject[workflows.StepEvidence]
	var report Risk
	if json.Unmarshal(item.Subject, &subject) == nil && len(subject.Risk) > 0 {
		_ = json.Unmarshal(subject.Risk, &report)
	}
	// Going on without the action takes the blocked change nowhere.
	blocked := report.Blocked() && answer.Answer == tasks.AnswerDo
	if blocked && strings.TrimSpace(reason) == "" {
		return tasks.Approval{}, &fault.Error{Kind: fault.ReasonRequired, Err: errors.New("the rails block this change; give a reason to force the approval")}
	}
	if blocked {
		if item.Hash != hash || item.State != tasks.Pending {
			return tasks.Approval{}, &fault.Error{Kind: fault.EvidenceChanged, Err: storage.ErrConflict}
		}
		// The audit event precedes the decision it explains.
		forced := Risk{Policy: report.Policy, Outcome: workflows.GateApprove, Facts: report.Facts, Judge: report.Judge}
		if err := h.recordGateEvent(ctx, tasks.Task{ID: item.TaskID, Step: item.Step}, tasks.ApprovalForced, id, forced, reason); err != nil {
			return tasks.Approval{}, err
		}
	}
	return h.approve(ctx, id, hash, reason, answer)
}

// Approve approves a pending approval whose evidence and authority did not change.
func (h *Approvals) Approve(ctx context.Context, id, hash, reason string) (tasks.Approval, error) {
	return h.approve(ctx, id, hash, reason, tasks.ActionAnswer{})
}

func (h *Approvals) approve(ctx context.Context, id, hash, reason string, answer tasks.ActionAnswer) (tasks.Approval, error) {
	item, err := h.Store.Approval(ctx, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	if item.Hash != hash {
		return tasks.Approval{}, &fault.Error{Kind: fault.EvidenceChanged, Err: storage.ErrConflict}
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(item.Subject, &subject); err != nil {
		return tasks.Approval{}, err
	}
	task, err := h.Store.Get(ctx, item.TaskID)
	if err != nil {
		return tasks.Approval{}, err
	}

	tree := evidence.Worktree{Workspaces: h.Workspaces, Path: h.Files.Workspace(task.ID), Artifacts: h.Files.TaskArtifacts(task.ID)}
	if tree.Project, err = h.Catalogs.ProjectRoot(ctx, task); err != nil {
		return tasks.Approval{}, err
	}
	var snapshot string
	var baseErr, snapshotErr error
	tree.Base, baseErr = h.Workspaces.Base(ctx, tree.Project, tree.Path, tree.Artifacts)
	if baseErr == nil {
		snapshot, _, snapshotErr = tree.Snapshot(ctx)
	}

	// Keep publication out of the policy check and decision transaction.
	// Workspace I/O finishes first, but a changed policy still takes precedence.
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	// Each later step checks its own authority before it runs, so only a
	// change to the gate itself supersedes the approval.
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	pinned, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return tasks.Approval{}, err
	}
	steps := pinned.TaskWorkflow(task.Project, task.Workflow).Steps
	if item.Step >= len(steps) {
		return tasks.Approval{}, fmt.Errorf("approval %s is outside its workflow", id)
	}
	ok, err := h.Guard.SameStepAuthority(ctx, task, pinned, steps[item.Step].ID)
	if err != nil {
		return tasks.Approval{}, err
	}
	if !ok {
		if err := h.Store.Supersede(ctx, id, item.Hash); err != nil {
			return tasks.Approval{}, err
		}
		h.Notify.Signal()
		return tasks.Approval{}, &fault.Error{Kind: fault.PolicyChanged, Err: errors.New("approval superseded because authority changed")}
	}
	// Evidence that a full disk kept from being read did not change.
	if err := errors.Join(baseErr, snapshotErr); errors.Is(err, syscall.ENOSPC) {
		return tasks.Approval{}, fmt.Errorf("capture approval evidence: %w: %w", storage.ErrDiskFull, err)
	}
	if baseErr != nil {
		return tasks.Approval{}, baseErr
	}
	if snapshotErr != nil || snapshot != subject.Snapshot {
		if err := h.Store.Supersede(ctx, id, item.Hash); err != nil {
			return tasks.Approval{}, err
		}
		h.Notify.Signal()
		return tasks.Approval{}, &fault.Error{Kind: fault.EvidenceChanged, Err: errors.New("approval superseded because workspace evidence changed")}
	}
	if err := CheckAnswer(pinned, subject.Action, answer); err != nil {
		return tasks.Approval{}, err
	}
	approval, err := h.Store.ApproveAction(ctx, id, hash, reason, answer)
	if err == nil {
		h.Notify.Signal()
	}
	return approval, err
}

func (h *Approvals) recordDecision(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	approval, err := h.Store.Decide(ctx, id, hash, decision, reason)
	if err == nil {
		h.Notify.Signal()
	}
	return approval, err
}

// PendingApprovals lists the approvals that wait for a person. It waits for the
// automatic decisions being taken, so that nobody is asked about one of them.
func (h *Approvals) PendingApprovals(ctx context.Context) ([]tasks.Approval, error) {
	h.Gates.Lock()
	defer h.Gates.Unlock()
	return h.Store.Approvals(ctx)
}

// HubStatus reads the dispatch state, with the tasks that wait for an approval.
// It waits for the automatic decisions being taken, as PendingApprovals does.
func (h *Approvals) HubStatus(ctx context.Context) (storage.HubStatus, error) {
	h.Gates.Lock()
	defer h.Gates.Unlock()
	return h.Store.HubStatus(ctx)
}

func (h *Approvals) pendingApprovalOf(ctx context.Context, taskID string) (tasks.Approval, error) {
	approvals, err := h.Store.Approvals(ctx)
	if err != nil {
		return tasks.Approval{}, err
	}
	if i := slices.IndexFunc(approvals, func(a tasks.Approval) bool { return a.TaskID == taskID }); i >= 0 {
		return approvals[i], nil
	}
	return tasks.Approval{}, fmt.Errorf("task %s has no pending approval", taskID)
}
