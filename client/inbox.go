package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Inbox item kinds, in the order the daemon lists them.
const (
	InboxApproval = "approval"
	InboxFailure  = "failure"
	// InboxDelivery is a succeeded task whose work could not go into a branch;
	// its Reason says why.
	InboxDelivery = "delivery"
	// InboxTrigger is a trigger that stopped working. It names no task, and its
	// Reason is the last error.
	InboxTrigger = "trigger"
	// InboxPaused is a paused task; its Reason is the pause reason.
	InboxPaused = "paused"
	// InboxCoordinator is a waiting coordinator that has used every wake it
	// may and keeps waiting for a person.
	InboxCoordinator = "coordinator"
	// InboxBudget is a task paused because a daily budget is spent.
	InboxBudget = "budget"
	// InboxAutonomyPaused says that the autonomy kill switch is on; it names
	// no task and its Reason is the one given with the pause.
	InboxAutonomyPaused = "autonomy_paused"
	// InboxDisk says that the disk of the state directory is running out of
	// room; it names no task. It comes first while no task can start, and last
	// while it is only a warning.
	InboxDisk = "disk"
	// InboxReady is finished work that waits on its own branch. It is only in
	// the Ready list of an [Inbox], because nothing stops while it waits.
	InboxReady = "ready"
)

// InboxItem is one thing that needs the operator, with the commands that resolve it.
type InboxItem struct {
	Kind string `json:"kind"` // InboxAutonomyPaused, InboxApproval, InboxFailure, InboxDelivery, InboxTrigger, InboxPaused,
	// InboxBudget, InboxCoordinator, InboxDisk, or InboxReady.
	TaskID string `json:"task_id"`
	// TriggerID names the trigger of an InboxTrigger item.
	TriggerID string     `json:"trigger_id,omitempty"`
	Workflow  string     `json:"workflow"`
	Project   string     `json:"project"`
	Summary   string     `json:"summary,omitempty"`
	Status    TaskStatus `json:"status"`
	Reason    string     `json:"reason,omitempty"`
	// Step, StepID and Member name the step an approval waits after.
	Step         int    `json:"step,omitempty"`
	StepID       string `json:"step_id,omitempty"`
	Member       string `json:"member,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	Hash         string `json:"hash,omitempty"`
	Revisions    int    `json:"revisions,omitempty"`
	MaxRevisions int    `json:"max_revisions,omitempty"`
	// Verdict and Findings are the reviewer's, as on [Approval].
	Verdict  string `json:"verdict,omitempty"`
	Findings string `json:"findings,omitempty"`
	// Risk is why the risk gate asks for a person, as on [Approval].
	Risk *ApprovalRisk `json:"risk,omitempty"`
	// Action is what approving carries out, as on [Approval].
	Action *ApprovalAction `json:"action,omitempty"`
	// Conflicts lists the files a failed delivery conflicts in.
	Conflicts []string `json:"conflicts,omitempty"`
	// Into is the branch that InboxReady work goes into by default, if there is one.
	Into string `json:"into,omitempty"`
	// Question is the decision that a task paused for PauseDecisionNeeded waits
	// on, with the paths to choose from.
	Question *TaskDecision `json:"question,omitempty"`
	// AnswerNeeded is the question that a task paused for PauseAnswerNeeded waits on.
	AnswerNeeded *AgentQuestion `json:"answer_needed,omitempty"`
	// ResumeAt is when a task paused for a provider limit is queued again.
	ResumeAt *time.Time `json:"resume_at,omitempty"`
	// Holds names the project whose queued tasks wait until this interrupted
	// task is reconciled.
	Holds string `json:"holds,omitempty"`
	// Retained is true while the unsaved work of this interrupted task waits in
	// its workspace to be reconciled. It holds no project.
	Retained bool `json:"retained,omitempty"`
	// NextActions are the exact goworker commands that resolve the item.
	NextActions []string `json:"next_actions"`
}

// Inbox is what needs the operator: a full disk and a paused autonomy first, then
// pending approvals, open
// failures, failed deliveries, triggers that stopped working, paused tasks, then coordinators out of wakes.
type Inbox struct {
	Items []InboxItem `json:"items"`
	// Ready lists the finished work that nobody delivered yet, newest first.
	Ready []InboxItem `json:"ready,omitempty"`
}

// Inbox returns what needs the operator, ordered by need.
func (c *Client) Inbox(ctx context.Context) (Inbox, error) {
	return call[Inbox](ctx, c, http.MethodGet, "/inbox", nil, 0)
}

// Superseded returns the IDs of failed or interrupted tasks that a newer task
// replaced: same workflow, project, parent, base and inputs, as a resubmission
// leaves them. Such a failure no longer needs the operator.
func Superseded(list []Task) map[string]bool {
	replaced := map[string]bool{}
	for _, old := range list {
		if old.Status != TaskFailed && old.Status != TaskInterrupted {
			continue
		}
		for _, next := range list {
			if next.Seq > old.Seq && next.Workflow == old.Workflow && next.Project == old.Project &&
				next.ParentID == old.ParentID && next.BaseTask == old.BaseTask && next.Acceptance == old.Acceptance && sameJSON(next.Inputs, old.Inputs) {
				replaced[old.ID] = true
				break
			}
		}
	}
	return replaced
}

func sameJSON(a, b json.RawMessage) bool {
	var left, right bytes.Buffer
	if json.Compact(&left, a) != nil || json.Compact(&right, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(left.Bytes(), right.Bytes())
}
