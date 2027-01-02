package storage

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// ErrRepinStale asks the publisher to recompute moves after a task advanced.
var ErrRepinStale = errors.New("task changed during publication")

// MaxTaskInputsBytes bounds the canonical inputs stored for a task.
const MaxTaskInputsBytes = 128 << 10

// Request describes a validated task admission request.
type Request struct {
	Workflow      string
	Project       string
	Inputs        json.RawMessage
	Key           string
	Signature     string
	Source        string
	ParentTaskID  string
	BaseTaskID    string // the task whose delivered commit this one starts from; may be empty
	Acceptance    string // what must be true for the work to be accepted; may be empty
	FollowUpLimit int
	// ParentAttempt fences submissions made by a running workflow step, which
	// can use a revision that is not active any more.
	ParentAttempt string
	// WaitForChild records whether the step that sent the child waits for it, so
	// that cancelling the parent cancels it. It needs ParentAttempt.
	WaitForChild bool
	// Branch pins an internal child to the parent revision and snapshot.
	Branch *tasks.BranchStart
	// Resolve makes the task one that resolves the conflicts of BaseTaskID.
	Resolve *tasks.ConflictResolution
	Trigger *TriggerAdmission
	// Mailbox posts the child's transitions to its parent even while the
	// parent is not waiting. It is set for children that a wake step asks for,
	// also if an earlier step sent them.
	Mailbox bool
	// HoldStart makes the task wait for a person while the start approval is on.
	// It is set for every task that no person asked for.
	HoldStart bool
}

// Gate describes an approval a task pauses on.
type Gate struct {
	Revision string
	Hash     string
	Subject  json.RawMessage
	Expires  time.Time
	// Session is the provider session of the last agent before the gate.
	// An unnamed revision may resume it. It may be empty.
	Session string
	// MaxRevisions is the number of revisions a reviewer can request here.
	MaxRevisions int
}

// StepCompletion records a step's evidence and its optional revision checkpoint.
type StepCompletion struct {
	Evidence json.RawMessage
	// ReviseSession replaces the checkpoint when set. An empty value clears it.
	ReviseSession *string
	// Rework, when set, sends the task back to an earlier step for another
	// round instead of advancing it.
	Rework *Rework
}

// Rework sends a task back from the reviewing step to an earlier step. The
// count of committed review_revise events of the reviewing task step is the
// durable round budget.
type Rework struct {
	// Target is the workflow position of the step that runs again.
	Target int
	// StepID and TargetID name the reviewing and the revised steps.
	StepID, TargetID string
	// MaxRounds is the round budget of the reviewing step.
	MaxRounds int
	// Verdict and Findings summarize the review; findings are clipped.
	Verdict, Findings string
}

// FeedEvent pairs a sequenced audit event with its task, if any.
type FeedEvent struct {
	tasks.Event
	TaskID *string
}

// MaxAgentEventBytes bounds the JSON payload of a recorded agent event.
const MaxAgentEventBytes = 4 << 10

// HubStatus is a snapshot of dispatch state and the active configuration.
type HubStatus struct {
	Paused      bool
	PausedBy    string // who paused: "operator" or "recovery"; empty unless Paused
	PausedWhy   string // free-text reason of the pause; may be empty
	ActiveTasks []string
	MaxSlots    int
	Queued      int
	Revision    *string
	// AutonomyPaused is set while the autonomy kill switch is on.
	AutonomyPaused *Autonomy
	// StartApproval is set while the new tasks that no person asked for wait
	// until one approves their start.
	StartApproval bool
	// Held lists, by project name, the projects whose queued tasks wait for
	// a person to reconcile their interrupted tasks. It is never nil.
	Held []HeldProject
	// Full lists, by project name, the projects whose queued tasks wait for a
	// place under max_parallel. It is never nil.
	Full []FullProject
	// Retained lists, in ID order, the unreconciled interrupted tasks that hold
	// only themselves: their workspace is the only copy of their work.
	Retained []string
}

// HeldProject is a project whose queued tasks are not claimed while Tasks,
// its unreconciled interrupted tasks in ID order, remain.
type HeldProject struct {
	Project string
	Tasks   []string
}

// FullProject is a project whose unfinished tasks take every place of its
// max_parallel while Waiting others need one to start.
type FullProject struct {
	Project          string
	MaxParallel      int
	Waiting          int
	Tasks            []string // those that take a place, in ID order
	AwaitingApproval []string // the ones of Tasks that wait for an approval
}

// Hold says how much dispatch an interrupted task stops until it is
// reconciled. HoldAll and HoldProject hold the project of the task; HoldTask
// holds no project.
type Hold string

// Holds of an interrupted task.
const (
	// HoldAll also pauses dispatch for every project, for an interruption that
	// may affect work outside its project.
	HoldAll Hold = "all"
	// HoldProject holds only the project of the task.
	HoldProject Hold = "project"
	// HoldTask keeps this task for recovery while dispatch continues.
	HoldTask Hold = "task"
)

// Token is a scoped operator token given to an external agent. Hash is the hex
// SHA-256 of its secret, which is stored nowhere but in the token's file.
type Token struct {
	Name, Hash, Scope    string
	CreatedAt, ExpiresAt time.Time
	RevokedAt            time.Time // zero while the token is not revoked
}

// Autonomy says who paused autonomy and why.
type Autonomy struct{ By, Why string }

// DayUsage is the work counted against a daily budget.
type DayUsage struct {
	// Tokens sums the input and output tokens of the recorded agent steps.
	// Unknown counts add nothing.
	Tokens int64
	// Started counts the tasks whose first attempt opened.
	Started int64
}

// Continuation identifies the unfinished invocation that a further one follows.
// It never carries a provider session ID or prompt text.
type Continuation struct {
	StepID      string
	Profile     string
	Provider    string
	PreviousLog string // state-relative path of the finished invocation's raw log
	FixAttempt  int
}

// StepUsage is what one agent step consumed. A nil count or cost is unknown,
// which is not the same as zero.
type StepUsage struct {
	// Attempt is the 1-based position of the attempt that ran the step. Only reads fill it.
	Attempt      int
	Step         int
	StepID       string
	Member       string
	Profile      string
	Provider     string
	Model        string
	Effort       string // as the profile asked for it; empty when it left it to the agent CLI
	StartedAt    time.Time
	Duration     time.Duration
	TokensIn     *int64
	TokensOut    *int64
	Cached       *int64
	Reasoning    *int64
	CostMicroUSD *int64
}

// ModelUsage sums runs that started on one UTC day for one provider and model.
type ModelUsage struct {
	Day, Provider, Model                                             string
	Members                                                          []string
	Attempts, UnknownAttempts                                        int
	UnknownOutputAttempts, UnknownCacheAttempts, UnknownCostAttempts int
	TokensIn, TokensOut, Cached, Reasoning, CostMicroUSD, DurationMS int64
}

// TaskWork is a task that ended, with what happened in it and what its steps consumed.
type TaskWork struct {
	tasks.Task
	EndedAt time.Time
	Events  []tasks.Event
	Steps   []StepUsage
}

// AttemptUsage is what one attempt consumed per (task, attempt, member, profile, provider).
// A nil count or cost is unknown, which is not the same as zero.
type AttemptUsage struct {
	TaskID       string
	Attempt      int    // 1-based position of the attempt among the task's attempts
	Member       string // empty for a step that named a profile directly
	Profile      string
	Provider     string
	StartedAt    time.Time
	Duration     time.Duration
	TokensIn     *int64
	TokensOut    *int64
	Cached       *int64
	Reasoning    *int64
	CostMicroUSD *int64
}

// EventPruneOptions configures retention of ephemeral stream events.
// Zero limits are not applied.
type EventPruneOptions struct {
	OlderThan time.Duration
	MaxBytes  int64
	DryRun    bool
}

// Wait reasons of a waiting coordinator.
const (
	// WakeBudgetSpent marks a coordinator whose wake budget is spent. It
	// waits for a person and never wakes or times out on its own.
	WakeBudgetSpent = "coordinator_budget_spent"
	// WakeDue marks a coordinator whose wake is due while its project has
	// no free reservation. Queued tasks of the project wait behind it.
	WakeDue = "coordinator_wake_due"
	// SendWakeDue prefixes the waiting reason when a send is due to resume.
	SendWakeDue = "project full, "
)

// MailboxEvent is an unconsumed mailbox entry of a waiting coordinator.
type MailboxEvent struct {
	Seq  int64
	Kind string
	At   time.Time
}

// WaitingTask is a waiting coordinator with the mailbox state its wake
// policy needs.
type WaitingTask struct {
	tasks.Task
	// Wakes counts the committed wakes of the task's current step.
	Wakes int
	// Mailbox lists the entries after the last wake, oldest first.
	Mailbox []MailboxEvent
	// OpenChildren counts the task's children that have not finished.
	OpenChildren int
}

// MailboxRound is what one coordinator wake consumed.
type MailboxRound struct {
	// Events are the mailbox entries the wake consumed, oldest first.
	Events []json.RawMessage
	// Latest holds the newest entry of each child through the wake, oldest first.
	Latest []json.RawMessage
}

// TaskPage is the unfinished tasks and one page of finished tasks, oldest first.
type TaskPage struct {
	Tasks []tasks.Task
	// Next is the oldest finished task in Tasks when older finished tasks
	// remain, to pass as before for the next page; empty otherwise.
	Next string
}

// AuditEvent is an audit event with the attempt that recorded it. Attempt is
// zero for events outside any attempt.
type AuditEvent struct {
	tasks.Event
	Attempt int
}

// TaskAudit is the evidence a report reads for one task.
type TaskAudit struct {
	Task      tasks.Task
	Steps     []StepUsage
	Events    []AuditEvent
	Approvals []tasks.Approval
}

// Repin identifies a task checked against the proposed revision.
type Repin struct {
	Conflict string
	Task     tasks.Task
	Wake     bool
	Quotas   []ProviderQuota
}

// QuotaNotice attributes a pause to a provider or to the revision of the
// attempt that saw an authority change.
type QuotaNotice struct {
	AttemptRevision         string
	Provider, Reason, Model string
	Exhausted               []string
	// Limits holds the quota windows of the choices in an exhausted profile.
	Limits []ProviderQuota
	// Revision is the one a limit was checked against. The pause fails with
	// ErrRepinStale if the task has another one by then.
	Revision string
	// Skip holds the limits to keep closed when the task is queued at once: after
	// a limit that another choice gets around, or after a move cut the attempt.
	Skip []ProviderQuota
}

// ProviderModel names an adapter and one of its models, or its default model
// when that is empty.
type ProviderModel struct{ Provider, Model string }

// ProviderQuota describes an active quota pause attributed to an adapter and, when known, a model.
type ProviderQuota struct {
	Provider, Model       string
	ExhaustedAt, RenewsAt time.Time
	Reason                string
}

// QuotaRecovered is the ready reason when a usage reading proves room.
const QuotaRecovered = "quota_recovered"

// QuotaWait identifies the exact pause a usage reading can release.
type QuotaWait struct {
	Task, Revision, Provider string
	Event                    int64
	RefusedAt, RenewsAt      time.Time
	Limits                   []ProviderQuota
	Guarded                  bool
}

// QuotaRecovery is the evidence recorded with an early ready event.
type QuotaRecovery struct {
	Reason   string          `json:"reason"`
	Provider string          `json:"provider"`
	ReadAt   time.Time       `json:"read_at"`
	RenewsAt time.Time       `json:"resume_at"`
	Limits   []ProviderQuota `json:"quotas,omitempty"`
}

// DispatchLimits sets the global slot limit and the project reservation limits.
// Projects absent from MaxParallel use a limit of one.
type DispatchLimits struct {
	Repins      []Repin
	MaxSlots    int
	MaxParallel map[string]int
	// Triggers maps active trigger IDs to their source identity.
	Triggers map[string]string
}
