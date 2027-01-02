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
	// ErrDiskFull reports that durable state could not be written because storage is full.
	ErrDiskFull = errors.New("disk is full")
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

// Store persists immutable revisions, FIFO tasks, fenced attempts, approvals, and audit events.
// Every audit event it writes names the actor of the context, if there is one
// (see tasks.WithActor).
type Store interface {
	Reader
	Revisions
	Queue
	Attempts
	Approvals
	Pauses
	Coordinators
	Triggers
	Dispatch
	Tokens
	Spending
	Audit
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
	// ModelUsageSince groups step runs that started at or after since.
	ModelUsageSince(ctx context.Context, since time.Time) ([]ModelUsage, error)
	// TaskSteps returns per-step usage rows for one task in execution order.
	TaskSteps(ctx context.Context, id string) ([]StepUsage, error)
	// WorkSince returns the tasks that ended at or after since, oldest first,
	// each with its events of the given kinds and its usage rows.
	WorkSince(ctx context.Context, since time.Time, kinds ...tasks.EventKind) ([]TaskWork, error)
	// Children returns the IDs of the tasks launched by one task, oldest first.
	Children(ctx context.Context, id string) ([]string, error)
	// ReportTree returns one task and every task below it, parents before
	// children, with their audit evidence, all read from one snapshot.
	// Events are limited to kinds.
	ReportTree(ctx context.Context, id string, kinds ...tasks.EventKind) ([]TaskAudit, error)
}

// Revisions keeps the immutable configuration revisions.
type Revisions interface {
	Publish(ctx context.Context, expected string, data []byte, limits DispatchLimits) (tasks.Revision, error)
	Revision(ctx context.Context, id string) (tasks.Revision, error)
	// QueuedRevisions returns the distinct configuration revisions that the
	// tasks that have not started yet are pinned to.
	QueuedRevisions(ctx context.Context) ([]string, error)
}

// Queue admits tasks and moves them outside of an attempt.
type Queue interface {
	Existing(ctx context.Context, key, signature string) (tasks.Task, error)
	Submit(ctx context.Context, revision string, request Request) (tasks.Task, error)
	// Queued returns the tasks that have not started yet, oldest first.
	Queued(ctx context.Context) ([]tasks.Task, error)
	Claim(ctx context.Context, retiring ...string) (tasks.Task, error)
	Cancel(ctx context.Context, id string) error
	// Handle marks a failed, interrupted, or cancelled task handled
	// with an operator note of 1 to tasks.MaxHandledNoteBytes bytes and records a
	// handled event. It returns ErrConflict for any other status.
	Handle(ctx context.Context, id, note string) error
	// Repin moves a task that can be repinned to revision and readies it. It
	// returns ErrConflict for any other task.
	Repin(ctx context.Context, id, revision string) (tasks.Task, error)
	// Reconcile records an action and its reconciliation, optionally admitting a retry atomically.
	Reconcile(ctx context.Context, id, action string, fields map[string]string) (tasks.Task, error)
}

// Attempts records the progress and the end of a running attempt. Every method
// takes the ID of the attempt, and an attempt that was replaced changes nothing.
type Attempts interface {
	// Advance records the current step's evidence and moves the cursor to the
	// next step, or back to completion.Rework's target with a review_revise
	// event. It returns ErrReworkLimit, writing nothing, when the rounds are spent.
	Advance(ctx context.Context, id, attempt string, completion StepCompletion, usage ...StepUsage) error
	// PassSteps moves the cursor past steps that need no run, with one event
	// for each: step_decided with the path that a decision takes, or
	// step_skipped. The first event is for the current step, and the others for
	// the ones right after it.
	PassSteps(ctx context.Context, id, attempt string, events []tasks.Event) error
	// RecordContinuation authorizes the next invocation of an unfinished step.
	// In one transaction it rejects a cancelling or stale attempt, enforces limit
	// against the committed step_continued events of the task step, then writes the
	// prior invocation's usage and the event. It returns ErrContinueLimit when the
	// budget is spent and ErrCancelRequested when the task is cancelling.
	RecordContinuation(ctx context.Context, taskID, attemptID string, step, limit int, record Continuation, usage StepUsage) error
	// RecordTimeoutContinuation commits retry authorization and pending usage
	// together, rejecting a cancelling or stale attempt.
	RecordTimeoutContinuation(ctx context.Context, id, attempt string, event tasks.Event, usage ...StepUsage) error
	// RecordStepUsage stores what one agent step consumed. It works after the attempt closed.
	RecordStepUsage(ctx context.Context, id, attempt string, usage StepUsage) error
	// RecordAgentEvents appends observations under the owning attempt without changing task state.
	RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error
	// Finish closes an attempt with a terminal status. An interrupted status
	// holds as Interrupt with HoldAll does.
	Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, usage ...StepUsage) error
	// Interrupt closes an attempt as interrupted with hold recorded on its
	// interrupted event, so the hold outlives a restart.
	Interrupt(ctx context.Context, id, attempt, reason string, delivery tasks.Delivery, hold Hold, usage ...StepUsage) error
	// Requeue closes an attempt that ended only because the daemon was stopping
	// and readies its task at the same step.
	Requeue(ctx context.Context, id, attempt string, usage ...StepUsage) error
}

// Approvals opens the gates of a workflow and records who decided them.
type Approvals interface {
	// PauseApproval closes the attempt and frees the execution slot while the gate waits for a decision.
	PauseApproval(ctx context.Context, id, attempt string, gate Gate) error
	Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error)
	// ApproveAction approves the action of an approval with what a person answered.
	ApproveAction(ctx context.Context, id, hash, reason string, answer tasks.ActionAnswer) (tasks.Approval, error)
	// RequestChanges ends a pending approval with the reviewer's feedback and
	// readies the task to run step again. It returns ErrRevisionLimit, leaving
	// the approval pending, when the gate has no revisions left.
	RequestChanges(ctx context.Context, id, hash, feedback string, step int) (tasks.Approval, error)
	Supersede(ctx context.Context, id, hash string) error
	Expire(ctx context.Context, now time.Time) error
}

// Pauses keeps the tasks that wait for a provider, a budget or a person.
type Pauses interface {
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
	// PauseQuestion moves a running attempt's task to paused until someone answers
	// question, keeping the provider session and the step.
	PauseQuestion(ctx context.Context, id, attempt, session string, question json.RawMessage) error
	// AnswerQuestion records the question_answered event of a task paused with
	// PauseQuestion and readies it at the same step. Questions count from 1. It
	// returns ErrConflict unless the task waits on that one.
	AnswerQuestion(ctx context.Context, id string, number int, answer json.RawMessage) error
	// ApproveStart queues a task that waits for the approval of its start.
	// It returns ErrConflict for any other task.
	ApproveStart(ctx context.Context, id string) error
	// RejectStart ends such a task as rejected, with the reason of the person.
	RejectStart(ctx context.Context, id, reason string) error
	// ActiveProviderQuotas projects active pauses by provider.
	ActiveProviderQuotas(ctx context.Context, now time.Time) ([]ProviderQuota, error)
	// QuotaWaits returns the active quota pauses, optionally for one task.
	QuotaWaits(ctx context.Context, now time.Time, id string) ([]QuotaWait, error)
	// ReadyQuota releases the matching pauses and records the reading in one transaction.
	ReadyQuota(ctx context.Context, provider string, readAt time.Time, waits []QuotaWait) ([]string, error)
	// DuePaused returns paused tasks whose resume time is at or before now.
	DuePaused(ctx context.Context, now time.Time) ([]tasks.Task, error)
	// LoginPaused returns paused tasks that wait for a provider login.
	LoginPaused(ctx context.Context) ([]tasks.Task, error)
	// ReadyPaused moves a task paused for a limit or login to ready.
	ReadyPaused(ctx context.Context, id string) error
}

// Coordinators keeps the tasks that wait for the tasks they launched.
type Coordinators interface {
	// Park closes a coordinator's running attempt and moves its task to waiting,
	// freeing the slot and project reservation. The cursor stays on the step and
	// the handoff is recorded on the waiting event.
	Park(ctx context.Context, id, attempt string, handoff json.RawMessage, usage ...StepUsage) error
	// ParkSend parks a workflow step. A nil list waits for autonomy to resume.
	ParkSend(ctx context.Context, id, attempt string, sent []string, usage ...StepUsage) error
	// WakeSend readies a workflow step without using coordinator mail or budgets.
	WakeSend(ctx context.Context, id string) error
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
}

// Triggers keeps what each trigger read, and finds what can fire it.
type Triggers interface {
	TriggerState(ctx context.Context, id string) (TriggerState, error)
	// TriggerStates returns the state of every active trigger, in ID order.
	TriggerStates(ctx context.Context) ([]TriggerState, error)
	TriggerEvents(ctx context.Context, id string, limit int) ([]tasks.Event, error)
	SetTriggerPaused(ctx context.Context, id string, paused bool) error
	SaveTrigger(ctx context.Context, state *TriggerState, events ...TriggerEvent) error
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
}

// Dispatch starts and stops the work of the hub, and resumes what a daemon left.
type Dispatch interface {
	// Pause stops dispatch until Resume and records who paused and why. It is
	// a no-op while the hub is already paused.
	Pause(ctx context.Context, source, reason string) error
	Resume(ctx context.Context) error
	// ResumeRecovery lifts the dispatch pause in one transaction. Unless force
	// is set it refuses while an interrupted task held with HoldAll is
	// unreconciled. It releases no held project.
	ResumeRecovery(ctx context.Context, force bool) error
	Recover(ctx context.Context) error
	// ResumeOrphans readies the running tasks that a daemon left when it was
	// killed, at the step they were in, and cancels the cancelling ones. A task
	// whose step was cut more than limit times in a row is interrupted and holds
	// its project. Call it instead of Recover, and only when no process of that
	// daemon is left.
	ResumeOrphans(ctx context.Context, limit int) error
	// SetAutonomy turns the autonomy kill switch on or off for who and records
	// an autonomy_paused or autonomy_resumed event. Repeating the current
	// setting records nothing and keeps the original reason.
	SetAutonomy(ctx context.Context, paused bool, who Autonomy) error
	// SetStartApproval turns the start approval on or off and records a
	// start_approval_on or start_approval_off event when it changes. Tasks that
	// already wait go on waiting.
	SetStartApproval(ctx context.Context, on bool) error
}

// Tokens keeps the scoped operator tokens.
type Tokens interface {
	// CreateToken stores a scoped token. It returns ErrConflict when the name
	// was ever used, so an audited name stands for one token.
	CreateToken(ctx context.Context, token Token) error
	// Tokens returns every scoped token, revoked and expired ones too.
	Tokens(ctx context.Context) ([]Token, error)
	// RevokeToken revokes a scoped token. Repeating it changes nothing.
	RevokeToken(ctx context.Context, name string) error
}

// Spending totals what the work consumed.
type Spending interface {
	// ModelTokensSince totals recorded input and output tokens by model for an adapter.
	ModelTokensSince(ctx context.Context, provider string, since time.Time) (map[string]int64, error)
	// ProfileTurns lists the adapters and models that ran a profile since a
	// time, the one that was used longest ago first.
	ProfileTurns(ctx context.Context, profile string, since time.Time) ([]ProviderModel, error)
	// DayUsage counts the work since a time; an empty project or workflow
	// counts any.
	DayUsage(ctx context.Context, since time.Time, project, workflow string) (DayUsage, error)
}

// Audit keeps the events that no attempt records.
type Audit interface {
	// RecordTaskEvent appends an audit event on an existing task without changing task state.
	RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error
	// RecordHubEvent appends an audit event that belongs to no task.
	RecordHubEvent(ctx context.Context, kind tasks.EventKind, data json.RawMessage) error
	// SetCommitNotifier installs the hub's wake function for successful commits.
	SetCommitNotifier(notify func())
	// PruneEvents deletes ephemeral events belonging to succeeded, failed, or
	// cancelled tasks according to opts, records one summary milestone event
	// when rows are removed, and runs PRAGMA incremental_vacuum. It returns the
	// number of deleted rows (or matching rows when opts.DryRun is true).
	PruneEvents(ctx context.Context, opts EventPruneOptions) (int64, error)
}
