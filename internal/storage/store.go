// Package storage defines use-case ports and shared sentinel errors consumed
// by the hub and implemented by adapters.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

var (
	// ErrNotFound reports that a requested revision, task, or approval does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict reports a stale revision, attempt, approval hash, key mismatch, or invalid transition.
	ErrConflict = errors.New("state conflict")
	// ErrFollowUpLimit reports that a parent has reached its follow-up limit.
	ErrFollowUpLimit = fmt.Errorf("%w: follow-up task limit reached", ErrConflict)
	// ErrPaused reports that task dispatch is paused until operator recovery completes.
	ErrPaused = errors.New("hub is paused")
	// ErrRevisionLimit reports that a gate has no revisions left. It is a conflict:
	// the approval stays pending and can still be approved or rejected.
	ErrRevisionLimit = fmt.Errorf("%w: revision limit reached", ErrConflict)
	// ErrContinueLimit reports that a step used every continuation its profile allows.
	ErrContinueLimit = fmt.Errorf("%w: continuation limit reached", ErrConflict)
	// ErrWakeLimit reports that a waiting coordinator used every wake its step
	// allows. The task keeps waiting, marked with WakeBudgetSpent.
	ErrWakeLimit = fmt.Errorf("%w: wake limit reached", ErrConflict)
	// ErrReworkLimit reports that a step used every rework round it allows.
	ErrReworkLimit = fmt.Errorf("%w: rework limit reached", ErrConflict)
	// ErrWakeDeferred reports that a due wake must wait because the
	// coordinator's project has no free reservation. The task keeps waiting.
	ErrWakeDeferred = fmt.Errorf("%w: project reservations are full", ErrConflict)
	// ErrAutonomyPaused reports that the autonomy kill switch refuses an action
	// no person asked for.
	ErrAutonomyPaused = errors.New("autonomy is paused")
	// ErrCancelRequested reports that an active attempt was interrupted by cancellation.
	ErrCancelRequested = errors.New("cancellation requested")
)

// described is an error that reads as its own text and still matches a
// sentinel with errors.Is, so a message does not repeat the sentinel's words.
type described struct {
	text string
	kind error
}

func (e described) Error() string { return e.text }
func (e described) Unwrap() error { return e.kind }

// Describe returns an error that says text and matches kind with errors.Is.
func Describe(kind error, format string, args ...any) error {
	return described{text: fmt.Sprintf(format, args...), kind: kind}
}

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
	FollowUpLimit int
	Trigger       *TriggerAdmission
	// Mailbox posts the child's transitions to its parent even while the
	// parent is not waiting. It is set for children launched by a wake step.
	Mailbox bool
}

// Gate describes an approval a task pauses on.
type Gate struct {
	Hash    string
	Subject json.RawMessage
	Expires time.Time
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
	// Held lists, by project name, the projects whose queued tasks wait for
	// a person to reconcile their interrupted tasks. It is never nil.
	Held []HeldProject
}

// HeldProject is a project whose queued tasks are not claimed while Tasks,
// its unreconciled interrupted tasks in ID order, remain.
type HeldProject struct {
	Project string
	Tasks   []string
}

// Hold says how much dispatch an interrupted task stops until it is
// reconciled. Every unreconciled interrupted task holds its own project.
type Hold string

// Holds of an interrupted task.
const (
	// HoldAll also pauses dispatch for every project, for an interruption that
	// may affect work outside its project.
	HoldAll Hold = "all"
	// HoldProject holds only the project of the task.
	HoldProject Hold = "project"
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
	StartedAt    time.Time
	Duration     time.Duration
	TokensIn     *int64
	TokensOut    *int64
	Cached       *int64
	Reasoning    *int64
	CostMicroUSD *int64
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

// Reader provides configuration, task, and approval queries to the HTTP adapter.
type Reader interface {
	Active(ctx context.Context) (tasks.Revision, error)
	Get(ctx context.Context, id string) (tasks.Task, error)
	List(ctx context.Context) ([]tasks.Task, error)
	// ListPage returns every unfinished task and the newest finished ones.
	ListPage(ctx context.Context, limit int, before string) (TaskPage, error)
	TaskStatuses(ctx context.Context) (map[string]tasks.Status, error)
	Approval(ctx context.Context, id string) (tasks.Approval, error)
	Approvals(ctx context.Context) ([]tasks.Approval, error)
	// Events returns matching audit events in order, or all events when kinds is empty.
	Events(ctx context.Context, id string, kinds ...tasks.EventKind) ([]tasks.Event, error)
	// Deliveries returns, by ID, the last event of each succeeded task whose
	// work was sent to a branch: delivery_started, delivered or
	// delivery_failed, or handled once a person dismissed a failure.
	Deliveries(ctx context.Context) (map[string]tasks.Event, error)
	EventsAfter(ctx context.Context, after int64, limit int, taskID string) ([]FeedEvent, error)
	HubStatus(ctx context.Context) (HubStatus, error)
	// UsageSince returns the attempts that started at or after since, oldest first.
	UsageSince(ctx context.Context, since time.Time) ([]AttemptUsage, error)
	// TaskSteps returns per-step usage rows for one task in execution order.
	TaskSteps(ctx context.Context, id string) ([]StepUsage, error)
	// Children returns the IDs of the tasks launched by one task, oldest first.
	Children(ctx context.Context, id string) ([]string, error)
	// ReportTree returns one task and every task below it, parents before
	// children, with their audit evidence, all read from one snapshot.
	// Events are limited to kinds.
	ReportTree(ctx context.Context, id string, kinds ...tasks.EventKind) ([]TaskAudit, error)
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

// QuotaNotice attributes a quota pause to its provider and deadline type.
type QuotaNotice struct {
	Provider, Reason, Model string
	Exhausted               []string
}

// ProviderQuota describes an active quota pause attributed to an adapter and, when known, a model.
type ProviderQuota struct {
	Provider, Model       string
	ExhaustedAt, RenewsAt time.Time
	Reason                string
}

// DispatchLimits sets the global slot limit and the project reservation limits.
// Projects absent from MaxParallel use a limit of one.
type DispatchLimits struct {
	MaxSlots    int
	MaxParallel map[string]int
	// Triggers maps active trigger IDs to their source identity.
	Triggers map[string]string
}

// Store persists immutable revisions, FIFO tasks, fenced attempts, approvals, and audit events.
// Every audit event it writes names the actor of the context, if there is one
// (see tasks.WithActor).
type Store interface {
	Reader
	Publish(ctx context.Context, expected string, data []byte, limits DispatchLimits) (tasks.Revision, error)
	Revision(ctx context.Context, id string) (tasks.Revision, error)
	Existing(ctx context.Context, key, signature string) (tasks.Task, error)
	Submit(ctx context.Context, revision string, request Request) (tasks.Task, error)
	TriggerState(ctx context.Context, id string) (TriggerState, error)
	// TriggerStates returns the state of every active trigger, in ID order.
	TriggerStates(ctx context.Context) ([]TriggerState, error)
	TriggerEvents(ctx context.Context, id string, limit int) ([]tasks.Event, error)
	// TriggeredDeliveries returns which of commits are deliveries of tasks that
	// a trigger started, directly or through their parents.
	TriggeredDeliveries(ctx context.Context, commits []string) ([]string, error)
	// NextFinished returns the first task that ended after cursor and fits the
	// filter, or an empty one and the cursor up to which there is none.
	NextFinished(ctx context.Context, filter FinishedFilter, cursor string) (task FinishedTask, end string, err error)
	// RecentFinished returns the last tasks that ended and fit the filter, newest first.
	RecentFinished(ctx context.Context, filter FinishedFilter, count int) ([]FinishedTask, error)
	// LedTo reports whether a trigger led to a task: it started the task, one
	// of its parents, or a task whose end started one of those.
	LedTo(ctx context.Context, trigger, taskID string) (bool, error)
	SetTriggerPaused(ctx context.Context, id string, paused bool) error
	SaveTrigger(ctx context.Context, state *TriggerState, events ...TriggerEvent) error
	Claim(ctx context.Context, retiring ...string) (tasks.Task, error)
	// Advance records the current step's evidence and moves the cursor to the
	// next step, or back to completion.Rework's target with a review_revise
	// event. It returns ErrReworkLimit, writing nothing, when the rounds are spent.
	Advance(ctx context.Context, id, attempt string, completion StepCompletion, usage ...StepUsage) error
	// PassSteps moves the cursor past steps that need no run, with one event
	// for each: step_decided with the path that a decision takes, or
	// step_skipped. The first event is for the current step, and the others for
	// the ones right after it.
	PassSteps(ctx context.Context, id, attempt string, events []tasks.Event) error
	// Finish closes an attempt with a terminal status. An interrupted status
	// holds as Interrupt with HoldAll does.
	Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, usage ...StepUsage) error
	// Interrupt closes an attempt as interrupted with hold recorded on its
	// interrupted event, so the hold outlives a restart.
	Interrupt(ctx context.Context, id, attempt, reason string, delivery tasks.Delivery, hold Hold, usage ...StepUsage) error
	Cancel(ctx context.Context, id string) error
	// Handle marks a failed, interrupted, or cancelled task handled
	// with an operator note of 1 to tasks.MaxHandledNoteBytes bytes and records a
	// handled event. It returns ErrConflict for any other status.
	Handle(ctx context.Context, id, note string) error
	Recover(ctx context.Context) error
	// ResumeOrphans readies the running tasks that a daemon left when it was
	// killed, at the step they were in, and cancels the cancelling ones. A task
	// whose step was cut more than limit times in a row is interrupted and holds
	// its project. Call it instead of Recover, and only when no process of that
	// daemon is left.
	ResumeOrphans(ctx context.Context, limit int) error
	// Requeue closes an attempt that ended only because the daemon was stopping
	// and readies its task at the same step.
	Requeue(ctx context.Context, id, attempt string, usage ...StepUsage) error
	Resume(ctx context.Context) error
	// Pause stops dispatch until Resume and records who paused and why. It is
	// a no-op while the hub is already paused.
	Pause(ctx context.Context, source, reason string) error
	// ResumeRecovery lifts the dispatch pause in one transaction. Unless force
	// is set it refuses while an interrupted task held with HoldAll is
	// unreconciled. It releases no held project.
	ResumeRecovery(ctx context.Context, force bool) error
	// Reconcile records an action and its reconciliation, optionally admitting a retry atomically.
	Reconcile(ctx context.Context, id, action string, fields map[string]string) (tasks.Task, error)
	// PauseApproval closes the attempt and frees the execution slot while the gate waits for a decision.
	PauseApproval(ctx context.Context, id, attempt string, gate Gate) error
	Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error)
	// RequestChanges ends a pending approval with the reviewer's feedback and
	// readies the task to run step again. It returns ErrRevisionLimit, leaving
	// the approval pending, when the gate has no revisions left.
	RequestChanges(ctx context.Context, id, hash, feedback string, step int) (tasks.Approval, error)
	Supersede(ctx context.Context, id, hash string) error
	Expire(ctx context.Context, now time.Time) error
	// RecordContinuation authorizes the next invocation of an unfinished step.
	// In one transaction it rejects a cancelling or stale attempt, enforces limit
	// against the committed step_continued events of the task step, then writes the
	// prior invocation's usage and the event. It returns ErrContinueLimit when the
	// budget is spent and ErrCancelRequested when the task is cancelling.
	RecordContinuation(ctx context.Context, taskID, attemptID string, step, limit int, record Continuation, usage StepUsage) error
	// ModelTokensSince totals recorded input and output tokens by model for an adapter.
	ModelTokensSince(ctx context.Context, provider string, since time.Time) (map[string]int64, error)
	// RecordStepUsage stores what one agent step consumed. It works after the attempt closed.
	RecordStepUsage(ctx context.Context, id, attempt string, usage StepUsage) error
	// PauseTask moves a running attempt's task to paused for reason, one of the
	// tasks pause reasons, until resumeAt (zero waits for the operator),
	// keeping the provider session so the work can continue.
	PauseTask(ctx context.Context, id, attempt string, resumeAt time.Time, session, reason string, notice ...QuotaNotice) error
	// PauseDecision moves a running attempt's task to paused until a person
	// chooses the path of its current step, keeping the provider session. The
	// paused event holds question, which says what was missing.
	PauseDecision(ctx context.Context, id, attempt, session string, question json.RawMessage) error
	// ChoosePath records the step_decided event of a person for a task paused
	// with PauseDecision, moves its cursor past the decision and readies it. It
	// returns ErrConflict unless the task waits at the step of the event.
	ChoosePath(ctx context.Context, id string, event tasks.Event) error
	// ActiveProviderQuotas projects active pauses by provider.
	ActiveProviderQuotas(ctx context.Context, now time.Time) ([]ProviderQuota, error)
	// DuePaused returns paused tasks whose resume time is at or before now.
	DuePaused(ctx context.Context, now time.Time) ([]tasks.Task, error)
	// LoginPaused returns paused tasks that wait for a provider login.
	LoginPaused(ctx context.Context) ([]tasks.Task, error)
	// ReadyPaused moves a task paused for a limit or login to ready.
	ReadyPaused(ctx context.Context, id string) error
	// Repin moves a task held for a repin to revision and readies it. It
	// returns ErrConflict for any other task.
	Repin(ctx context.Context, id, revision string) (tasks.Task, error)
	// Park closes a coordinator's running attempt and moves its task to waiting,
	// freeing the slot and project reservation. The cursor stays on the step and
	// the handoff is recorded on the waiting event.
	Park(ctx context.Context, id, attempt string, handoff json.RawMessage, usage ...StepUsage) error
	// DueWakes returns every waiting task with its mailbox state, oldest first.
	// The caller applies the step's wake policy.
	DueWakes(ctx context.Context) ([]WaitingTask, error)
	// Wake readies a waiting task and records a coordinator_woken event that
	// consumes the mailbox through throughSeq. The count of committed wakes of
	// the task step is the durable budget: at limit the task keeps waiting with
	// reason WakeBudgetSpent and Wake returns ErrWakeLimit. When the task's
	// project has no free reservation, Wake marks the task with WakeDue, which
	// holds the project's queued tasks, and returns ErrWakeDeferred.
	Wake(ctx context.Context, id string, throughSeq int64, limit int) error
	// MailboxRound reads the mailbox entries with a sequence in (after,
	// through] and the newest entry of each child through that sequence.
	MailboxRound(ctx context.Context, id string, after, through int64) (MailboxRound, error)
	// EndWaiting ends a waiting task with a final status, and with hold if it
	// is interrupted. It refuses to end it as succeeded while children are open
	// or mailbox entries are unread.
	EndWaiting(ctx context.Context, id string, status tasks.Status, reason string, delivery tasks.Delivery, hold Hold) error
	// Queued returns the tasks that have not started yet, oldest first.
	Queued(ctx context.Context) ([]tasks.Task, error)
	// QueuedRevisions returns the distinct configuration revisions that the
	// tasks that have not started yet are pinned to.
	QueuedRevisions(ctx context.Context) ([]string, error)
	// DayUsage counts the work since a time; an empty project or workflow
	// counts any.
	DayUsage(ctx context.Context, since time.Time, project, workflow string) (DayUsage, error)
	// SetAutonomy turns the autonomy kill switch on or off for who and records
	// an autonomy_paused or autonomy_resumed event. Repeating the current
	// setting records nothing and keeps the original reason.
	SetAutonomy(ctx context.Context, paused bool, who Autonomy) error
	// CreateToken stores a scoped token. It returns ErrConflict when the name
	// was ever used, so an audited name stands for one token.
	CreateToken(ctx context.Context, token Token) error
	// Tokens returns every scoped token, revoked and expired ones too.
	Tokens(ctx context.Context) ([]Token, error)
	// RevokeToken revokes a scoped token. Repeating it changes nothing.
	RevokeToken(ctx context.Context, name string) error
	// RecordHubEvent appends an audit event that belongs to no task.
	RecordHubEvent(ctx context.Context, kind tasks.EventKind, data json.RawMessage) error
	// SetCommitNotifier installs the hub's wake function for successful commits.
	SetCommitNotifier(notify func())
	// RecordAgentEvents appends observations under the owning attempt without changing task state.
	RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error
	// RecordTaskEvent appends an audit event on an existing task without changing task state.
	RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error
	// PruneEvents deletes ephemeral events belonging to succeeded, failed, or
	// cancelled tasks according to opts, records one summary milestone event
	// when rows are removed, and runs PRAGMA incremental_vacuum. It returns the
	// number of deleted rows (or matching rows when opts.DryRun is true).
	PruneEvents(ctx context.Context, opts EventPruneOptions) (int64, error)
}
