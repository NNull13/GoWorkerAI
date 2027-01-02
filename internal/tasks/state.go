// Package tasks defines the durable runtime records shared by the daemon
// and its run store.
package tasks

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Status is the durable state of a task.
type Status string

// Task statuses persisted by the run store.
const (
	Queued           Status = "queued"
	Running          Status = "running"
	Cancelling       Status = "cancelling"
	AwaitingApproval Status = "awaiting_approval"
	Ready            Status = "ready"
	Succeeded        Status = "succeeded"
	Failed           Status = "failed"
	Cancelled        Status = "cancelled"
	Interrupted      Status = "interrupted"
	// TaskRejected ends a task whose approval the operator rejected.
	TaskRejected Status = "rejected"
	// Paused holds a task with its workspace and step; its Reason is one of
	// the pause reasons and says what resumes it.
	Paused Status = "paused"
	// Waiting holds a task until its workflow children finish or its
	// coordinator can wake. It holds no slot or project reservation.
	Waiting Status = "waiting"
)

// SourceWorkflow identifies tasks admitted by a workflow step.
const SourceWorkflow = "workflow"

// IsParallelWorkflow identifies reserved branch workflow names.
func IsParallelWorkflow(id string) bool { return strings.HasPrefix(id, "parallel/") }

// ParallelWorkflow names a branch of a published workflow. label is what people
// see, and can have any character.
func ParallelWorkflow(parent, step, branch, label string) string {
	return "parallel/" + parent + "/" + step + "/" + branch + "/" + label
}

// ResolutionStart starts the acceptance criteria of a task that resolves a
// conflict. Intake knows a copy of such a task by it.
const ResolutionStart = "The task was already done and approved"

// ConflictResolution is what a task needs to resolve the conflicts between the
// approved work of another task and a branch. It is recorded when the task is
// queued.
type ConflictResolution struct {
	Of   string `json:"of"`   // the task whose delivery conflicted
	Into string `json:"into"` // the target branch
	// Ours is the approved commit, Theirs the tip of Into, and Start the merge
	// of both, with conflict markers, that the task starts from.
	Ours   string   `json:"ours"`
	Theirs string   `json:"theirs"`
	Start  string   `json:"start"`
	Files  []string `json:"files"`
	// Choices are the Files that have no markers to remove.
	Choices []string `json:"choices,omitempty"`
}

// BranchStart is where the branches of one round of a parallel step start. The
// parent records Ref alone before the snapshot exists, and then all of it; each
// branch gets it with its admission.
type BranchStart struct {
	// Ref keeps Snapshot, the commit with the content of the parent's workspace.
	Ref      string `json:"ref"`
	Snapshot string `json:"snapshot,omitempty"`
	// Base is the commit that the parent's own changes are measured against.
	Base string `json:"base,omitempty"`
	// Through is the sequence of the parent's event with the snapshot. It
	// identifies the round.
	Through int64 `json:"through,omitempty"`
}

// SendBatch is what a workflow step decided to send. The step records it before
// it admits the first task, and always goes on from that record.
type SendBatch struct {
	Step     string `json:"step"`
	Workflow string `json:"workflow"`
	Project  string `json:"project"`
	// Revision is the configuration that the tasks run with.
	Revision string     `json:"revision"`
	Wait     bool       `json:"wait"`
	Items    []SendItem `json:"items,omitempty"`
	// File is the state-relative file with the items that do not fit in an
	// event, and Digest is its SHA-256.
	File   string `json:"file,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// SendItem is one task of a batch.
type SendItem struct {
	Key    string          `json:"key"`
	Inputs json.RawMessage `json:"inputs"`
}

// SentTasks is the durable outcome of one round of a workflow step.
type SentTasks struct {
	Step  string   `json:"step"`
	Tasks []string `json:"tasks"`
	Wait  bool     `json:"wait"`
}

// Pause reasons: the Reason of a Paused task. A provider limit, a retry window
// and a spent budget have a ResumeAt; the others wait for the operator.
const (
	// PauseProviderLimit waits for the reset time the provider reported.
	PauseProviderLimit = "provider_limit"
	// PauseRetryWindow waits a fixed time when the provider gave no reset time.
	PauseRetryWindow = "retry_window"
	// PauseLoginRequired waits for the operator to log in to the provider and resume.
	PauseLoginRequired = "login_required"
	// PauseConfigChanged waits for the operator to repin the task: its next
	// step runs with different authority in the active revision.
	PauseConfigChanged = "config_changed"
	// PauseBudget waits for the next day because a daily budget of the rails
	// is spent.
	PauseBudget = "budget"
	// PauseDecisionNeeded waits for a person to choose the path of a decision
	// that a missing value leaves open. It can take days, so meanwhile the task
	// holds no reservation of its project.
	PauseDecisionNeeded = "decision_needed"
	// PauseStartApproval waits for a person to approve the start of a task that
	// an agent, a trigger or a token created. Nothing of it ran yet, so it holds
	// no reservation of its project.
	PauseStartApproval = "start_approval"
	// PauseAnswerNeeded waits for whoever requested the task to answer a question
	// of an agent. It can take days, so meanwhile the task holds no reservation
	// of its project.
	PauseAnswerNeeded = "answer_needed"
)

// ReadyPathChosen is the reason of a ready task whose path a person chose. It
// waits for a reservation of its project like a queued task, because it gave up
// its own while it waited for the person.
const ReadyPathChosen = "path_chosen"

// ReadyAnswered is the reason of a ready task whose question has an answer. It
// waits for a reservation like one with ReadyPathChosen.
const ReadyAnswered = "answered"

// Reasons of the ready event of a task that goes on after a pause: the usage
// limit is over, or the operator logged in. The step runs again on the work it
// had done.
const (
	ReadyQuotaElapsed = "quota_elapsed"
	ReadyLoginResumed = "login_resumed"
	// ReadyLimitSkipped: the operator did not wait for the limit and moved the
	// task to a revision where another provider can go on.
	ReadyLimitSkipped = "limit_skipped"
)

// ReadyDaemonStopped is the reason of the ready event of a task whose step was
// cut because the daemon stopped: the step runs again on the work it had done.
const ReadyDaemonStopped = "daemon_stopped"

// QueuedStartApproved is the reason of the queued event of a task whose start a
// person approved.
const QueuedStartApproved = "start_approved"

// Task is a workflow submission pinned to a configuration revision.
// Seq orders admissions. Deduplicated indicates an idempotent submission
// that returned an existing task.
type Task struct {
	ID           string
	Seq          int64
	Revision     string
	Workflow     string
	Project      string
	Inputs       json.RawMessage
	Status       Status
	Step         int
	AttemptID    string
	ResumeAt     time.Time // Paused for a provider limit or retry window: when to queue the task again
	SessionID    string    // provider session to continue; set while paused or queued after a pause
	Reason       string
	Delivery     *Delivery
	Deduplicated bool
	// Source is who admitted the task: operator, token/NAME, agent,
	// trigger/ID, workflow, or recovery.
	Source string
	// ParentID is the task that launched this one, if any.
	ParentID string
	// BaseTaskID is the task whose delivered commit this one starts from, if any.
	BaseTaskID string
	// Acceptance says what must be true for the work to be accepted, if anyone did.
	Acceptance string
	// ReviseSession is the provider session for the named revision target.
	ReviseSession string
	// HandledAt is when the operator marked the task handled; zero while open.
	HandledAt time.Time
	// HandledNote is the operator's note recorded with HandledAt.
	HandledNote string
	// Superseded is set only by a task page: a failed or interrupted task
	// that a newer task with the same workflow, project, parent, base and inputs replaced,
	// or a failed parallel branch, whose parent is the one to look at.
	Superseded bool
}

// CanRepin reports whether the operator can move the task to the active
// revision: a changed step waits for that, and a usage limit need not be waited
// out when the active revision has another provider.
func (t Task) CanRepin() bool {
	return t.Status == Paused && (t.Reason == PauseConfigChanged || t.Reason == PauseProviderLimit || t.Reason == PauseRetryWindow)
}

// branchParts splits the reserved workflow name of a branch into its parent
// workflow, step, name and label.
func (t Task) branchParts() (parts []string, ok bool) {
	parts = strings.SplitN(strings.TrimPrefix(t.Workflow, "parallel/"), "/", 4)
	return parts, IsParallelWorkflow(t.Workflow) && len(parts) == 4
}

// Branch returns the name and the label of the branch that a task runs, both
// empty if it runs a whole workflow.
func (t Task) Branch() (name, label string) {
	if parts, ok := t.branchParts(); ok {
		return parts[2], parts[3]
	}
	return "", ""
}

// WorkflowTitle is the workflow of a task as people see it: a branch shows its
// parent workflow and its label.
func (t Task) WorkflowTitle() string {
	if parts, ok := t.branchParts(); ok {
		return parts[0] + " \u00b7 " + parts[3]
	}
	return t.Workflow
}

// MaxHandledNoteBytes bounds the note that marks a task handled.
const MaxHandledNoteBytes = 500

// Handled reports whether the operator marked the task handled.
func (t Task) Handled() bool { return !t.HandledAt.IsZero() }

// CanHandle reports whether a task in this status can be marked handled.
func (s Status) CanHandle() bool {
	switch s {
	case Failed, Interrupted, Cancelled:
		return true
	default:
		return false
	}
}

// Delivery identifies the local branch created for a task and its original tip.
type Delivery struct {
	Branch string
	Commit string
	// Into and Method are the target of the automatic delivery that follows
	// the success of the task. Empty means that none does.
	Into   string
	Method string
}

// Approval records the subject and decision state for one task step.
// Hash identifies the exact subject that the operator reviews.
type Approval struct {
	ID        string
	TaskID    string
	AttemptID string
	Step      int
	Hash      string
	Subject   json.RawMessage
	State     ApprovalState
	Expires   time.Time
	// Feedback is the reviewer's request for changes, set once the approval
	// is in the changes_requested state.
	Feedback string
	// Revisions counts the revisions requested at this gate before this approval.
	Revisions int
	// MaxRevisions is the number of revisions the gate allows.
	MaxRevisions int
}

// Revision identifies an immutable configuration snapshot.
// Data contains the canonical JSON bytes.
type Revision struct {
	Repinned       []string
	RepinConflicts map[string]string
	ID             string
	Data           []byte
}

// Event is an audit record associated with a task and ordered by Seq.
type Event struct {
	Seq  int64
	Kind EventKind
	Step int
	Data json.RawMessage
	At   time.Time
}

// WaitsToStart reports whether a person must approve the task before it starts.
func (t Task) WaitsToStart() bool { return t.Status == Paused && t.Reason == PauseStartApproval }

// Terminal reports whether the task has left the queue with a final outcome.
func (s Status) Terminal() bool {
	switch s {
	case Succeeded, Failed, Cancelled, Interrupted, TaskRejected:
		return true
	default:
		return false
	}
}

// CanTransition reports whether the runtime can move between two task statuses.
func CanTransition(from, to Status) bool {
	switch from {
	case Queued, Ready:
		return to == Running || to == Cancelled
	case Running:
		return to == Cancelling || to == AwaitingApproval || to == Succeeded || to == Failed || to == Interrupted || to == Paused || to == Waiting
	case Waiting:
		// Succeeded ends an idle coordinator that has no open children and no
		// news; Interrupted follows a failed delivery of its workspace.
		return to == Ready || to == Cancelled || to == Failed || to == Succeeded || to == Interrupted
	case Paused:
		// Queued and TaskRejected answer a task that waits for a person to
		// approve its start.
		return to == Ready || to == Cancelled || to == Failed || to == Queued || to == TaskRejected
	case Cancelling:
		return to == Cancelled || to == Interrupted
	case AwaitingApproval:
		return to == Ready || to == Failed || to == Cancelled || to == TaskRejected
	default:
		return false
	}
}

// ApprovalState is the durable state of an approval.
type ApprovalState string

// Approval states persisted by the run store.
const (
	ApprovalCancelledState ApprovalState = "cancelled"
	Pending                ApprovalState = "pending"
	Approved               ApprovalState = "approved"
	Rejected               ApprovalState = "rejected"
	Expired                ApprovalState = "expired"
	Superseded             ApprovalState = "superseded"
	// ChangesRequested ends an approval whose reviewer asked for a revision;
	// the gate's subject step runs again and opens a new approval.
	ChangesRequested ApprovalState = "changes_requested"
)

// Decision is the action requested by the operator at an approval gate.
type Decision string

// Supported approval decisions.
const (
	Approve        Decision = "approve"
	Reject         Decision = "reject"
	RequestChanges Decision = "request_changes"
)

// MaxFeedbackBytes bounds the reviewer feedback of a request for changes.
const MaxFeedbackBytes = 8 << 10

// Subject binds the execution authority and workspace snapshot to ordered
// evidence. E is the runtime's step evidence record.
// JSON tags define the canonical bytes of the approval subject; changing them changes the stored subject and its hash.
type Subject[E any] struct {
	Policy   string `json:"policy_revision"`
	Snapshot string `json:"snapshot"`
	Evidence []E    `json:"evidence"`
	// Risk is the risk gate's report on the change: policy, outcome, the
	// reasons a person must decide, facts and judgement. It is data only.
	Risk json.RawMessage `json:"risk,omitempty"`
	// Action is what happens once it is approved. Without it the task only goes
	// on to its next step.
	Action *Action `json:"action,omitempty"`
}

// EventKind identifies the durable audit event.
type EventKind string

// Audit events other than task status changes.
const (
	StepCompleted EventKind = "step_completed"
	// StepDecided records the path that a decision step takes, or keeps in a
	// later round, and advances the step cursor.
	StepDecided EventKind = "step_decided"
	// QuestionAnswered records the answer to the question that an agent asked. The
	// step cursor stays, because the step runs again with the answer.
	QuestionAnswered EventKind = "question_answered"
	// StepSkipped advances the step cursor past a step that the task does not
	// run, because its decisions took another path.
	StepSkipped EventKind = "step_skipped"
	// CheckFailed records a failed check without advancing the step cursor.
	CheckFailed EventKind = "check_failed"
	// CheckQueued records that a check waits for a free check slot of its project.
	CheckQueued EventKind = "check_queued"
	// CheckPassed records a check step that succeeded, after any repairs.
	CheckPassed EventKind = "check_passed"
	// ToolStarted records that a step is about to use a tool that acts outside. Without
	// the end of the step after it, nobody knows whether the tool acted.
	ToolStarted EventKind = "tool_started"
	// BranchPushed records that the push of an action made a branch in the remote.
	// It tells a later try whose branch it is.
	BranchPushed EventKind = "branch_pushed"
	// FixAttemptStarted records a retry of the preceding step without advancing the cursor.
	FixAttemptStarted EventKind = "fix_attempt_started"
	// FixAttemptCompleted records a finished retry without advancing the step cursor.
	FixAttemptCompleted EventKind = "fix_attempt_completed"
	// StepContinued authorizes one more invocation of an unfinished agent step. It
	// leaves the cursor in place and carries no session ID or prompt.
	StepContinued EventKind = "step_continued"
	// ReviewRevise sends a reviewed step back for another round. Its data holds
	// the reviewing and the revised step IDs, the one-based round, the round
	// limit, the verdict, and a findings excerpt.
	ReviewRevise EventKind = "review_revise"
	// MemberQueued records that a role step waits for a free team member.
	MemberQueued EventKind = "member_queued"
	// MemberAssigned records the team member that runs a role step.
	MemberAssigned EventKind = "member_assigned"
	// ModelSelected and ModelFallback record the sticky model for a task step.
	ModelSelected EventKind = "model_selected"
	ModelFallback EventKind = "model_fallback"

	ApprovalApproved   EventKind = "approval_approved"
	ApprovalRejected   EventKind = "approval_rejected"
	ApprovalExpired    EventKind = "approval_expired"
	ApprovalCancelled  EventKind = "approval_cancelled"
	ApprovalSuperseded EventKind = "approval_superseded"
	// ApprovalChangesRequested records a revision request. Its data holds the
	// approval ID, the revision number, and the feedback length, not the feedback.
	ApprovalChangesRequested EventKind = "approval_changes_requested"
	// ApprovalAuto records an automatic decision of the risk gate with its
	// policy, outcome, facts and judgement.
	ApprovalAuto EventKind = "approval_auto"
	// ApprovalForced records a person approving a change the rails block,
	// with the blocking facts and the written reason.
	ApprovalForced EventKind = "approval_forced"
	// WorkspaceCreated records the branch a task's workspace started from.
	WorkspaceCreated EventKind = "workspace_created"
	// WorkspaceSetUp records that the setup command of the project prepared the
	// workspace.
	WorkspaceSetUp EventKind = "workspace_set_up"
	// DeliveryStarted records that a succeeded task's work is on its way into
	// a branch, and again with the merged commit just before the branch moves,
	// so a delivery that stopped halfway can be told apart after a restart.
	DeliveryStarted EventKind = "delivery_started"
	// Delivered records that a branch has the task's work.
	Delivered EventKind = "delivered"
	// DeliveryFailed records why the work could not go into a branch, which
	// was left as it was.
	DeliveryFailed EventKind = "delivery_failed"
	// ConflictReturned records on a task the new one that resolves the conflicts
	// of its delivery.
	ConflictReturned EventKind = "conflict_returned"
	// BudgetExhausted records that a daily budget of the rails holds work.
	BudgetExhausted EventKind = "budget_exhausted"
	// RailBlockedAdmission records a trigger or agent submission the rails refused.
	RailBlockedAdmission EventKind = "rail_blocked_admission"
	// AutonomyPaused and AutonomyResumed record the autonomy kill switch.
	AutonomyPaused  EventKind = "autonomy_paused"
	AutonomyResumed EventKind = "autonomy_resumed"
	// StartApprovalOn and StartApprovalOff record the switch that holds the new
	// tasks of agents, triggers and tokens until a person approves their start.
	StartApprovalOn  EventKind = "start_approval_on"
	StartApprovalOff EventKind = "start_approval_off"
	TriggerFired     EventKind = "trigger_fired"
	TriggerSkipped   EventKind = "trigger_skipped"
	TriggerAdmitted  EventKind = "trigger_admitted"
	TriggerError     EventKind = "trigger_error"
	TriggerPaused    EventKind = "trigger_paused"
	TriggerResumed   EventKind = "trigger_resumed"
	ConfigPublished  EventKind = "config_published"
	// TokenCreated and TokenRevoked record the scoped operator tokens by name.
	TokenCreated EventKind = "token_created"
	TokenRevoked EventKind = "token_revoked"
	// WebhookKeyCreated records a new key of a webhook trigger, never the key.
	WebhookKeyCreated EventKind = "webhook_key_created"
	HubPaused         EventKind = "hub_paused"
	HubResumed        EventKind = "hub_resumed"
	BrokerCall        EventKind = "broker_call"
	AgentMessage      EventKind = "agent_message"
	AgentToolCall     EventKind = "agent_tool_call"
	AgentToolResult   EventKind = "agent_tool_result"
	AgentFileChange   EventKind = "agent_file_change"
	AgentUsage        EventKind = "agent_usage"
	AgentError        EventKind = "agent_error"
	AgentSession      EventKind = "agent_session"
	AgentNote         EventKind = "agent_note"
	AgentFollowUp     EventKind = "agent_followup"
	// TaskHandled records the operator's note marking a failed, rejected,
	// interrupted, or cancelled task handled.
	TaskHandled EventKind = "handled"
	// TaskRepinned records that the operator moved a held task to the active
	// revision; its data holds the previous and the new revision.
	TaskRepinned EventKind = "repinned"
	// PartialWorkSaved records the state-relative path of a failed task patch, or the
	// branch that holds the work when a patch cannot.
	PartialWorkSaved EventKind = "partial_work_saved"
	// Mailbox records a child task's outcome on its parent, in the same
	// transaction as the child's transition. It carries no transcript.
	Mailbox EventKind = "mailbox"
	// WorkflowSending marks an idempotent step that is sending work. Its data is
	// the SendBatch of a workflow step or the BranchStart of a parallel one.
	WorkflowSending EventKind = "workflow_sending"
	// CancelRequested records that a person cancelled a task with others below it,
	// before the first one stops, and again with done after the last one, so a
	// restart finishes a cancellation that was cut.
	CancelRequested EventKind = "cancel_requested"
	// TasksSent records the children of a workflow step.
	TasksSent EventKind = "tasks_sent"
	// CoordinatorWoken readies a waiting coordinator. Its data holds the last
	// mailbox sequence the wake consumes and the one-based wake number.
	CoordinatorWoken EventKind = "coordinator_woken"
	// CoordinatorBudgetSpent records once that a waiting coordinator has used
	// every wake its step allows; the task keeps waiting for a human.
	CoordinatorBudgetSpent EventKind = "coordinator_budget_spent"
	// ArtifactPruned records deletion of a terminal task's artifact file by retention.
	ArtifactPruned EventKind = "artifact_pruned"
)

// maxWorkTitle bounds the characters of a title.
const maxWorkTitle = 120

// Title names a task by its summary, or by the first line of its first text input.
func (t Task) Title() string {
	var inputs map[string]any
	_ = json.Unmarshal(t.Inputs, &inputs) // Admission validated them.
	names := []string{"summary", "brief", "issue", "title", "goal", "prompt", "request"}
	rest := make([]string, 0, len(inputs))
	for name := range inputs {
		rest = append(rest, name)
	}
	slices.Sort(rest)
	for _, name := range append(names, rest...) {
		text, _ := inputs[name].(string)
		line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
		if runes := []rune(line); len(runes) > maxWorkTitle {
			line = string(runes[:maxWorkTitle-1]) + "…"
		}
		if line != "" {
			return line
		}
	}
	return t.WorkflowTitle()
}
