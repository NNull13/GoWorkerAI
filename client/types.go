package client

import (
	"encoding/json"
	"time"
)

// Revision is an immutable configuration revision.
type Revision struct {
	// Repinned lists the unfinished tasks that moved to this revision, and
	// RepinConflicts says why the others could not. Only a publication with
	// Repin sets them.
	Repinned       []string          `json:"repinned,omitempty"`
	RepinConflicts map[string]string `json:"repin_conflicts,omitempty"`
	ID             string            `json:"id"`
	Data           []byte            `json:"data"` // The daemon sends the canonical JSON bytes as a base64 string.
}

// ConfigDoctor contains the active revision and its project folder diagnostics.
type ConfigDoctor struct {
	Revision Revision        `json:"revision"`
	Projects []ProjectDoctor `json:"projects"`
}

// ProjectDoctor is the result of checking access to a project's Git working tree.
type ProjectDoctor struct {
	Project string `json:"project"`
	Folder  string `json:"folder"`
	Status  string `json:"status"`
	OK      bool   `json:"ok"`
}

// PublishConfigRequest contains the configuration and its publication condition.
type PublishConfigRequest struct {
	// Repin moves the tasks that the publication would stop to the new revision.
	Repin    bool            `json:"repin,omitempty"`
	Expected string          `json:"expected"` // The active revision ID or "none" if there is no active revision.
	Config   json.RawMessage `json:"config"`
	Confirm  bool            `json:"confirm"` // Confirms reviewed authority changes.
}

// PreviewConfigRequest contains a configuration to compare with the active one.
type PreviewConfigRequest struct {
	Config json.RawMessage `json:"config"`
}

// ConfigPreview says what publishing a configuration would change.
type ConfigPreview struct {
	Active    string         `json:"active"`    // The active revision ID, or "none".
	Changes   []ConfigChange `json:"changes"`   // Those of permissions come first.
	Authority []string       `json:"authority"` // What the publication asks to confirm, as in [APIError.Changes].
	Stops     []string       `json:"stops"`     // The unfinished tasks that would wait for a repin.
}

// ConfigChange is one difference between the active configuration and another.
type ConfigChange struct {
	Kind string `json:"kind"` // added, removed or changed.
	// Thing is tool, project, profile, member, workflow, step, trigger, skill,
	// rule, webhooks or setting.
	Thing string `json:"thing"`
	// Name is the ID of the thing, or the path of a rule or a setting.
	Name string `json:"name,omitempty"`
	// Workflow is where a step or a rule is, and Project where a rule is.
	Workflow string `json:"workflow,omitempty"`
	Project  string `json:"project,omitempty"`
	// Within says where a step inside another one is.
	Within string `json:"within,omitempty"`
	// Field is the path of what changed in the thing. It is empty when the whole
	// thing was added or removed, and for a rule or a setting.
	Field string `json:"field,omitempty"`
	// Old and New are the values as the configuration has them, without secrets.
	Old json.RawMessage `json:"old,omitempty"`
	New json.RawMessage `json:"new,omitempty"`
	// Permission says that it changes what may run, what may start work, or what
	// a rule lets through.
	Permission bool `json:"permission"`
	// Secret says that Old and New leave out a secret. Both are missing when
	// nothing else changed.
	Secret bool `json:"secret,omitempty"`
}

// SubmitTaskRequest identifies the workflow, project, and inputs for a new task.
type SubmitTaskRequest struct {
	Workflow string          `json:"workflow"`
	Project  string          `json:"project"`
	Inputs   json.RawMessage `json:"inputs"`        // A JSON object. Defaults to an empty object.
	Key      string          `json:"key,omitempty"` // Optional idempotency key.
	// BaseTask is a succeeded task of the same project whose delivered commit
	// the new task starts from. Empty starts from the project's base branch.
	BaseTask string `json:"base_task,omitempty"`
	// Acceptance says what must be true for the work to be accepted, one
	// criterion per line. Every agent of the task gets it.
	Acceptance string `json:"acceptance,omitempty"`
}

// Decision is the action an operator takes at an approval gate.
type Decision string

// Decisions accepted by the daemon.
const (
	DecisionApprove        Decision = "approve"
	DecisionReject         Decision = "reject"
	DecisionRequestChanges Decision = "request_changes"
	// DecisionSkip goes on without the action of an approval, and DecisionDone
	// counts it as done when nobody knows whether it happened.
	DecisionSkip Decision = "skip"
	DecisionDone Decision = "done"
)

// DecisionRequest contains a decision and the full hash of the subject it applies to.
// It is the request body of [Client.Decide].
type DecisionRequest struct {
	Decision Decision `json:"decision"`
	Hash     string   `json:"hash"`
	Reason   string   `json:"reason,omitempty"`   // Required when rejecting, or approving what the rails block.
	Feedback string   `json:"feedback,omitempty"` // Required, up to 8 KiB, when requesting changes.
	// Data corrects what the action of an approval receives, up to 48 KiB. It
	// replaces all of ApprovalAction.Data and goes only with approve.
	Data json.RawMessage `json:"data,omitempty"`
	// ConfirmProtected repeats ActionTarget.Protected to approve an action on a
	// protected branch. Set it only when a person confirmed that branch.
	ConfirmProtected string `json:"confirm_protected,omitempty"`
}

// TaskStatus identifies the daemon's current state for a task.
type TaskStatus string

// Task states returned by the daemon.
const (
	TaskQueued           TaskStatus = "queued"
	TaskRunning          TaskStatus = "running"
	TaskCancelling       TaskStatus = "cancelling"
	TaskAwaitingApproval TaskStatus = "awaiting_approval"
	TaskReady            TaskStatus = "ready"
	TaskSucceeded        TaskStatus = "succeeded"
	TaskFailed           TaskStatus = "failed"
	TaskCancelled        TaskStatus = "cancelled"
	TaskInterrupted      TaskStatus = "interrupted"
	// TaskRejected marks a task whose approval the operator rejected.
	TaskRejected TaskStatus = "rejected"
	// TaskPaused keeps a task's workspace and step until what its Reason
	// names is resolved; see the Pause reasons.
	TaskPaused TaskStatus = "paused"
	// TaskWaiting is a coordinator parked until its child tasks report.
	TaskWaiting TaskStatus = "waiting"
)

// Pause reasons: the Reason of a TaskPaused task.
const (
	PauseProviderLimit = "provider_limit" // resumes at ResumeAt
	PauseRetryWindow   = "retry_window"   // resumes at ResumeAt
	PauseLoginRequired = "login_required" // log in to the provider, then resume
	PauseBudget        = "budget"         // a daily budget is spent; resumes at ResumeAt
	PauseConfigChanged = "config_changed" // repin the task to continue
	// PauseDecisionNeeded waits until a person chooses the path of a decision
	// that a missing value leaves open: see Task.Question.
	PauseDecisionNeeded = "decision_needed"
	// PauseStartApproval waits until a person approves the start of the task,
	// with [Client.DecideStart].
	PauseStartApproval = "start_approval"
	// PauseAnswerNeeded waits until whoever requested the task answers the
	// question of an agent: see Task.AnswerNeeded.
	PauseAnswerNeeded = "answer_needed"
)

// Task is a queued or executed workflow submission.
type Task struct {
	ID       string          `json:"id"`
	Seq      int64           `json:"seq"`
	Revision string          `json:"revision"`
	Workflow string          `json:"workflow"`
	Project  string          `json:"project"`
	Inputs   json.RawMessage `json:"inputs"`
	// InputsClipped is true in a list when Inputs leaves something out.
	InputsClipped bool       `json:"inputs_clipped,omitempty"`
	Status        TaskStatus `json:"status"`
	Step          int        `json:"step"`
	AttemptID     string     `json:"attempt_id,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	ResumeAt      *time.Time `json:"resume_at,omitempty"` // paused: when the daemon queues the task again
	Delivery      *Delivery  `json:"delivery,omitempty"`
	// Integration says where the work of a succeeded task stands on its way
	// into a branch. A list sets it only once the work was delivered.
	Integration  *Integration `json:"integration,omitempty"`
	Steps        []TaskStep   `json:"steps,omitempty"`
	Deduplicated bool         `json:"deduplicated"`
	// Source is who admitted the task, for example operator, agent, workflow, or recovery.
	Source string `json:"source,omitempty"`
	// ParentID is the task that launched this one, if any.
	ParentID string `json:"parent_id,omitempty"`
	// BaseTask is the task whose delivered commit this one starts from, if any.
	BaseTask string `json:"base_task,omitempty"`
	// Resolves is the task whose delivery conflicts this one resolves, and
	// ResolvedBy are the tasks that resolve this one's. Only GET /tasks/{id}
	// sets them, and [Client.ResolveConflict] sets Resolves.
	Resolves   string   `json:"resolves,omitempty"`
	ResolvedBy []string `json:"resolved_by,omitempty"`
	// Acceptance says what must be true for the work to be accepted, if anyone did.
	Acceptance string `json:"acceptance,omitempty"`
	// Handled is true once the operator marked a failed, interrupted, or
	// cancelled task handled. Count only unhandled ones as open failures.
	Handled     bool       `json:"handled"`
	HandledAt   *time.Time `json:"handled_at,omitempty"`
	HandledNote string     `json:"handled_note,omitempty"`
	// Children lists the tasks this one launched. Only GET /tasks/{id} sets it.
	Children []string `json:"children,omitempty"`
	// Decisions are the paths that the task took, in order. Only
	// GET /tasks/{id} sets it.
	Decisions []TaskDecision `json:"decisions,omitempty"`
	// Question is the decision that a task paused for PauseDecisionNeeded waits
	// on. Answer it with [Client.ChoosePath]. Only GET /tasks/{id} sets it.
	Question *TaskDecision `json:"question,omitempty"`
	// AnswerNeeded is the question of an agent that a task paused for
	// PauseAnswerNeeded waits on. Answer it with [Client.AnswerTask]. Answers are
	// the ones that it got before, in order. Only GET /tasks/{id} sets them.
	AnswerNeeded *AgentQuestion `json:"answer_needed,omitempty"`
	Answers      []AgentAnswer  `json:"answers,omitempty"`
	// Superseded is true for a failed or interrupted task that a newer task
	// with the same workflow, project, parent, base and inputs replaced. Only
	// GET /tasks sets it.
	Superseded bool `json:"superseded,omitempty"`
}

// AgentQuestion is what an agent of a task asks whoever requested it. Number
// counts the questions of the task from 1.
type AgentQuestion struct {
	Number int    `json:"number"`
	Step   string `json:"step"`
	Text   string `json:"text"`
}

// AgentAnswer is a question of an agent with the answer that it got.
type AgentAnswer struct {
	AgentQuestion
	Answer string    `json:"answer"`
	By     Actor     `json:"by"`
	At     time.Time `json:"at"`
}

// AnswerTaskRequest answers question Number of a task, so a late answer never
// reaches another question. Answer has at most MaxAnswerBytes.
type AnswerTaskRequest struct {
	Number int    `json:"number"`
	Answer string `json:"answer"`
}

// MaxAnswerBytes bounds an answer, and MaxAnswerTaskBytes the request body of
// [Client.AnswerTask].
const (
	MaxAnswerBytes     = 8 << 10
	MaxAnswerTaskBytes = 64 << 10
)

// Who gave a decision its path: the By of a [TaskDecision].
const (
	// DecidedByRules says that the rules of the path were met, or, for the last
	// path, those of no other one.
	DecidedByRules = "rules"
	// DecidedByUnknown says that a value was missing and the workflow names the
	// path to take then.
	DecidedByUnknown = "unknown"
	// DecidedByPerson says that a value was missing and a person chose.
	DecidedByPerson = "person"
	// DecidedByRound says that an earlier round took the path and a later one
	// keeps it.
	DecidedByRound = "kept"
)

// TaskDecision is a decision step of a task: the path that it took and why, or
// the question that the task waits on.
type TaskDecision struct {
	// Step is the ID of the decision step.
	Step string `json:"step"`
	// Path is the path taken, By who gave it, and Label how a person reads it.
	// A question has none of them.
	Path  string `json:"path,omitempty"`
	Label string `json:"label,omitempty"`
	By    string `json:"by,omitempty"`
	// Now is the path that the rules give in a later round when it is not the
	// one that the task keeps.
	Now string `json:"now,omitempty"`
	// Missing names the fields without a value that left the choice open.
	Missing []string `json:"missing,omitempty"`
	// Readings are the rules read, in order, until one path was taken.
	Readings []DecisionReading `json:"readings,omitempty"`
	// Paths are the ones to choose from. Only a question has them.
	Paths []DecisionPath `json:"paths,omitempty"`
}

// DecisionReading is a rule of a path with the value that it found.
type DecisionReading struct {
	Path  string `json:"path"`
	Field string `json:"field"`
	Is    string `json:"is"`
	Value string `json:"value"`
	// Got is the start of the value. It is nil when there was none.
	Got *string `json:"got,omitempty"`
	// Met is yes, no, or unknown.
	Met string `json:"met"`
}

// DecisionPath is a path that a person can choose.
type DecisionPath struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	// Finish says that the task ends after the steps of the path.
	Finish bool `json:"finish,omitempty"`
}

// ChoosePathRequest names the path to take at a decision. Decision is the Step
// of the task's Question, so a late answer never reaches another question.
type ChoosePathRequest struct {
	Decision string `json:"decision"`
	Path     string `json:"path"`
}

// StartDecisionRequest approves or rejects the start of a task paused for
// [PauseStartApproval]. Decision is [DecisionApprove] or [DecisionReject]. Reason,
// at most 2000 bytes, tells the coordinator of the task why it was rejected.
type StartDecisionRequest struct {
	Decision Decision `json:"decision"`
	Reason   string   `json:"reason,omitempty"`
}

// StartApproval turns the start approval on or off.
type StartApproval struct {
	On bool `json:"on"`
}

// MaxStartDecisionBytes bounds the request bodies of [Client.DecideStart] and
// [Client.SetStartApproval].
const MaxStartDecisionBytes = 16 << 10

// TryDecisionRequest asks which path a decision step gives for some values.
type TryDecisionRequest struct {
	// Decision is the step as the configuration writes it in JSON. The steps
	// inside its paths can be left out.
	Decision json.RawMessage `json:"decision"`
	// Values holds a text, a number, a boolean, or a list of texts for each
	// field that the rules read. A field that is null or not there is missing.
	Values map[string]json.RawMessage `json:"values,omitempty"`
}

// MaxTryDecisionBytes bounds the request body of [Client.TryDecision].
const MaxTryDecisionBytes = 128 << 10

// MaxChoosePathBytes bounds the request body of [Client.ChoosePath].
const MaxChoosePathBytes = 4 << 10

// ListTasksOptions controls a task list request. Zero values return the
// default page of finished tasks, the newest ones.
type ListTasksOptions struct {
	// Limit is how many finished tasks to return, 1 to 1000. Zero means 200.
	Limit int
	// Before is a task ID: return finished tasks older than it.
	Before string
}

// TaskPage is every unfinished task and one page of finished ones, oldest
// first. In a list, a task's Inputs hold only the fields a list shows, clipped:
// board_id, summary, and the first line of the main text. Then InputsClipped is
// true, and GetTask returns the full inputs.
type TaskPage struct {
	Tasks []Task `json:"tasks"`
	// Next is the oldest finished task in Tasks when older finished tasks
	// remain. Pass it as Before to read them.
	Next string `json:"next,omitempty"`
}

// TaskStep is what one agent step of a task consumed. A null count or cost is
// unknown, which is not the same as zero.
type TaskStep struct {
	Step       int    `json:"step"`
	StepID     string `json:"step_id"`
	Member     string `json:"member,omitempty"`
	Profile    string `json:"profile"`
	Provider   string `json:"provider"`
	DurationMS int64  `json:"duration_ms"`
	TokensIn   *int64 `json:"tokens_in"`
	TokensOut  *int64 `json:"tokens_out"`
	// TokensCached counts input tokens served from the provider cache.
	TokensCached *int64 `json:"tokens_cached"`
	CostMicroUSD *int64 `json:"cost_micro_usd"`
}

// Delivery identifies the local branch created for a task and its original tip.
type Delivery struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

// States of an [Integration].
const (
	IntegrationPending   = "pending" // the work is only on its task branch
	IntegrationRunning   = "running"
	IntegrationDelivered = "delivered"
	IntegrationFailed    = "failed" // Into was left as it was; Reason says why
)

// Integration is the delivery of a task's work into a local branch.
type Integration struct {
	State string `json:"state,omitempty"`
	// Into is the target branch. While pending it is the one a delivery uses
	// by default, empty if there is none.
	Into string `json:"into,omitempty"`
	// Protected says that Into is a protected branch, which a person must
	// confirm by name. Once delivered, it says that a person did.
	Protected bool `json:"protected,omitempty"`
	// Untested says that Into is protected and the project has no check, so
	// nothing tests the work.
	Untested bool   `json:"untested,omitempty"`
	Method   string `json:"method,omitempty"` // merge or squash
	// Commit is the commit that brought the work into the branch, or the tip
	// of a branch that already had it.
	Commit string `json:"commit,omitempty"`
	Actor  Actor  `json:"actor,omitzero"` // operator, or auto for rails.git.integrate
	// KeepBranch says that the task branch was asked to stay.
	KeepBranch bool   `json:"keep_branch,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// Conflicts lists the files that conflict with the target branch.
	Conflicts []string `json:"conflicts,omitempty"`
	// Log is the state-relative path of the check's log, if the check ran.
	Log string     `json:"log,omitempty"`
	At  *time.Time `json:"at,omitempty"`
}

// MaxDeliverTaskBytes bounds the request body of [Client.DeliverTask].
const MaxDeliverTaskBytes = 4 << 10

// DeliverTaskRequest is the request body of [Client.DeliverTask]. Empty fields
// take the values of rails.git.integrate, else the task's base branch and merge.
type DeliverTaskRequest struct {
	Into       string `json:"into,omitempty"`
	Method     string `json:"method,omitempty"` // merge or squash
	KeepBranch bool   `json:"keep_branch,omitempty"`
	// DryRun merges without running the check, moving a branch or recording
	// anything.
	DryRun bool `json:"dry_run,omitempty"`
	// ConfirmProtected repeats the name of the target branch when it is
	// protected. Set it only when a person confirmed that branch.
	ConfirmProtected string `json:"confirm_protected,omitempty"`
}

// MaxResolveConflictBytes bounds the request body of [Client.ResolveConflict].
const MaxResolveConflictBytes = 4 << 10

// ResolveConflictRequest is the request body of [Client.ResolveConflict]. An
// empty Into is the branch of the last delivery, else the default target.
type ResolveConflictRequest struct {
	Into string `json:"into,omitempty"`
}

// Event records a daemon action in global sequence order.
type Event struct {
	Seq    int64           `json:"seq"`
	TaskID *string         `json:"task_id"`
	Kind   string          `json:"kind"`
	Step   int             `json:"step"`
	Data   json.RawMessage `json:"data"`
	At     time.Time       `json:"at"`
}

// EventList is a complete list of events. The feed returns an [EventsPage].
type EventList struct {
	Events []Event `json:"events"`
}

// EventsOptions controls an event feed request. Zero values use the default
// page size, return immediately, and include events from all tasks and the hub.
type EventsOptions struct {
	Limit int
	Wait  time.Duration
	Task  string
}

// EventsPage contains one page and the cursor to pass to the next request.
type EventsPage struct {
	Events []Event `json:"events"`
	Next   int64   `json:"next"`
	More   bool    `json:"more,omitempty"` // later events already waited when the page was made
}

// HubStatus reports dispatch state and the active configuration revision.
type HubStatus struct {
	Paused      bool     `json:"paused"`
	PausedBy    string   `json:"paused_by,omitempty"`  // "operator" or "recovery"
	PausedWhy   string   `json:"paused_why,omitempty"` // reason given with the pause
	ActiveTasks []string `json:"active_tasks"`
	MaxSlots    int      `json:"max_slots"`
	Queued      int      `json:"queued"`
	Revision    *string  `json:"revision"`
	// AutonomyPaused is set while the autonomy kill switch is on.
	AutonomyPaused *Autonomy `json:"autonomy_paused,omitempty"`
	// StartApproval is true while the new tasks of agents, triggers and tokens
	// wait until a person approves their start.
	StartApproval bool `json:"start_approval,omitempty"`
	// Held lists the projects whose queued tasks wait for their interrupted
	// tasks to be reconciled. Other projects go on unless Paused is set.
	Held []HeldProject `json:"held"`
	// Full lists the projects whose queued tasks wait for a place under the
	// max_parallel of the project.
	Full []FullProject `json:"full"`
	// Retained lists the interrupted tasks whose unsaved work waits in their
	// workspace to be reconciled. They hold no project.
	Retained []string `json:"retained,omitempty"`
	// Disk is set while the disk of the state directory is running out of room.
	Disk *DiskWarning `json:"disk,omitempty"`
}

// DiskWarning says how much room the disk of the state directory has left.
// While Blocked, no new task starts.
type DiskWarning struct {
	FreeBytes    int64  `json:"free_bytes"`
	MinimumBytes int64  `json:"minimum_bytes"`
	Blocked      bool   `json:"blocked,omitempty"`
	Message      string `json:"message"`
}

// HeldProject is a project whose queued tasks are not started until each of
// Tasks, its unreconciled interrupted tasks, is reconciled. NextActions
// inspect and reconcile the oldest one.
type HeldProject struct {
	Project     string   `json:"project"`
	Tasks       []string `json:"tasks"`
	NextActions []string `json:"next_actions"`
}

// FullProject is a project whose unfinished tasks take every place of its
// max_parallel. Waiting counts the tasks that need one to start, Tasks lists
// those that take a place, and AwaitingApproval the ones of them that wait for
// an approval.
type FullProject struct {
	Project          string   `json:"project"`
	MaxParallel      int      `json:"max_parallel"`
	Waiting          int      `json:"waiting"`
	Tasks            []string `json:"tasks"`
	AwaitingApproval []string `json:"awaiting_approval"`
}

// Autonomy says who paused autonomy and why.
type Autonomy struct {
	By  string `json:"by"`
	Why string `json:"why"`
}

// AutonomyResult reports whether autonomy is paused after the request.
type AutonomyResult struct {
	Paused bool `json:"paused"`
}

// ApprovalState identifies the state of an approval request.
type ApprovalState string

// Approval states returned by the daemon.
const (
	ApprovalPending    ApprovalState = "pending"
	ApprovalApproved   ApprovalState = "approved"
	ApprovalRejected   ApprovalState = "rejected"
	ApprovalExpired    ApprovalState = "expired"
	ApprovalCancelled  ApprovalState = "cancelled"
	ApprovalSuperseded ApprovalState = "superseded"
	// ApprovalChangesRequested marks an approval whose reviewer asked for a revision.
	ApprovalChangesRequested ApprovalState = "changes_requested"
)

// Approval describes a decision request and the subject it would authorize.
type Approval struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"task_id"`
	AttemptID string          `json:"attempt_id"`
	Step      int             `json:"step"`
	Hash      string          `json:"hash"`
	Subject   json.RawMessage `json:"subject"` // Binds execution authority, the workspace snapshot, and ordered step evidence.
	State     ApprovalState   `json:"state"`
	ExpiresAt time.Time       `json:"expires_at"`
	// Revisions counts the revisions requested at this gate before this approval. Omitted when zero.
	Revisions int `json:"revisions,omitempty"`
	// MaxRevisions is the number of revisions the gate allows.
	MaxRevisions int `json:"max_revisions,omitempty"`
	// Feedback is the reviewer's request, set once the state is changes_requested.
	Feedback string `json:"feedback,omitempty"`
	// Verdict and Findings come from the last reviewed typed handoff with a
	// string verdict field; findings are cut at MaxReportExcerptBytes.
	Verdict  string `json:"verdict,omitempty"`
	Findings string `json:"findings,omitempty"`
	// Risk is the risk gate's assessment, when the gate made one.
	Risk *ApprovalRisk `json:"risk,omitempty"`
	// Action is what approving lets happen. Without it the task goes on to its
	// next step.
	Action *ApprovalAction `json:"action,omitempty"`
}

// ApprovalAction is the one action that an approval is for. Approving it allows
// exactly this data on this target.
type ApprovalAction struct {
	Step string `json:"step"`
	// Name is a built-in action (merge, open_pull_request or ready_pull_request)
	// or a tool, and Kind is builtin, mail, webhook or code.
	Name  string          `json:"name"`
	Kind  string          `json:"kind"`
	About string          `json:"about,omitempty"`
	Data  json.RawMessage `json:"data"`
	// Fixed says that Data cannot be corrected, because it names the target.
	Fixed bool `json:"fixed,omitempty"`
	// Required names the fields of Data that need a value.
	Required []string      `json:"required,omitempty"`
	Target   *ActionTarget `json:"target,omitempty"`
	// Why says why it asks: policy, rule, rails, autonomy, protected, changed,
	// failed (it did nothing) or uncertain (nobody knows whether it happened).
	// Detail adds the rule or the failure in words.
	Why    string `json:"why"`
	Detail string `json:"detail,omitempty"`
	// Done are the actions that already happened, and Next those that follow.
	Done []ActionDone `json:"done,omitempty"`
	Next []ActionNext `json:"next,omitempty"`
}

// ActionTarget is the existing thing that an action changes.
type ActionTarget struct {
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	// DefaultBranch is what Branch is when the data of the action names none.
	DefaultBranch string `json:"default_branch,omitempty"`

	Before string `json:"before,omitempty"` // its state now, such as draft
	After  string `json:"after,omitempty"`  // its state after the action
	Checks string `json:"checks,omitempty"` // passed, failed or pending
	// Protected is a branch whose name has to be repeated to approve the action.
	Protected string `json:"protected,omitempty"`
	// Untested says that nothing tests the result.
	Untested bool `json:"untested,omitempty"`
}

// ActionDone is an action that happened, with what it gave back.
type ActionDone struct {
	Step   string          `json:"step"`
	Name   string          `json:"name"`
	Result json.RawMessage `json:"result,omitempty"`
}

// ActionNext is an action that follows: the data known by now, and where the
// rest comes from.
type ActionNext struct {
	Step string                     `json:"step"`
	Name string                     `json:"name"`
	Data map[string]json.RawMessage `json:"data,omitempty"`
	From map[string]string          `json:"from,omitempty"`
	Asks string                     `json:"asks"` // always, by_rule or never
}

// ApprovalList is the pending approvals, oldest first.
type ApprovalList struct {
	Approvals []Approval `json:"approvals"`
}

// ApprovalRisk is why the risk gate left an approval to a person.
type ApprovalRisk struct {
	Policy  string `json:"policy"`            // always, by_risk, or never.
	Outcome string `json:"outcome"`           // human, or the automatic decision the gate attempted.
	Blocked bool   `json:"blocked,omitempty"` // A rail blocks the change: approving it needs a reason.
	// Reasons are the facts and rules that need a person, most severe first.
	Reasons []string `json:"reasons,omitempty"`
	// Codes holds the stable code of each reason, in the same order:
	// rail_blocked, rails_require, judge_needs_human, judge_verdict,
	// policy_always, elevated_risk, check_not_passed, unconfined or
	// autonomy_paused.
	Codes []string `json:"codes,omitempty"`
}

// MaxHandleTaskBytes bounds the request body of [Client.HandleTask].
const MaxHandleTaskBytes = 4 << 10

// MaxHandledNoteBytes bounds the note that marks a task handled.
const MaxHandledNoteBytes = 500

// HandleTaskRequest is the request body of [Client.HandleTask].
type HandleTaskRequest struct {
	Note string `json:"note"` // Required, up to MaxHandledNoteBytes bytes.
}

// Acceptance reports whether the daemon accepted a cancellation or decision.
type Acceptance struct {
	Accepted  bool     `json:"accepted"`
	Cancelled []string `json:"cancelled,omitempty"` // tasks a tree cancellation asked to stop, root first
}

// PauseResult reports whether the daemon paused dispatch.
type PauseResult struct {
	Paused bool `json:"paused"`
}

// ResumeResult reports whether the daemon resumed. Held lists the projects
// that stay held after it, since resuming releases none.
type ResumeResult struct {
	Resumed bool          `json:"resumed"`
	Held    []HeldProject `json:"held,omitempty"`
}

// ErrorResponse is the JSON body returned when an endpoint fails.
type ErrorResponse struct {
	Changes []string `json:"changes,omitempty"`
	// Stops lists the unfinished tasks an unconfirmed publication would hold
	// for a repin.
	Stops   []string `json:"stops,omitempty"`
	Code    string   `json:"code"`
	Message string   `json:"message"`
}

// UsageAttempt is what one attempt consumed. A null count or cost is unknown,
// which is not the same as zero.
type UsageAttempt struct {
	TaskID     string    `json:"task_id"`
	Attempt    int       `json:"attempt"`
	Member     string    `json:"member,omitempty"`
	Profile    string    `json:"profile"`
	Provider   string    `json:"provider"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	TokensIn   *int64    `json:"tokens_in"`
	TokensOut  *int64    `json:"tokens_out"`
	// TokensCached counts input tokens served from the provider cache, and
	// TokensReasoning the output tokens spent on reasoning.
	TokensCached    *int64 `json:"tokens_cached"`
	TokensReasoning *int64 `json:"tokens_reasoning"`
	CostMicroUSD    *int64 `json:"cost_micro_usd"`
}

// UsageTotal sums the attempts that started on one UTC day for one profile
// and provider. Sums cover only attempts that reported a value; the unknown
// counts say how many did not.
type UsageTotal struct {
	Day                 string `json:"day"`
	Profile             string `json:"profile"`
	Provider            string `json:"provider"`
	Attempts            int    `json:"attempts"`
	UnknownAttempts     int    `json:"unknown_attempts"`      // attempts with no token usage
	UnknownCostAttempts int    `json:"unknown_cost_attempts"` // attempts with no cost
	TokensIn            int64  `json:"tokens_in"`
	TokensOut           int64  `json:"tokens_out"`
	TokensCached        int64  `json:"tokens_cached"`
	TokensReasoning     int64  `json:"tokens_reasoning"`
	CostMicroUSD        int64  `json:"cost_micro_usd"`
	DurationMS          int64  `json:"duration_ms"`
}

// UsageModel sums step runs by UTC start day, provider and model.
// An empty Model is the provider default. Unknown counts accompany the sums of reported values.
type UsageModel struct {
	Day                   string   `json:"day"`
	Provider              string   `json:"provider"`
	Model                 string   `json:"model"`
	Members               []string `json:"members"`
	Attempts              int      `json:"attempts"`
	UnknownAttempts       int      `json:"unknown_attempts"`
	UnknownOutputAttempts int      `json:"unknown_output_attempts"`
	UnknownCacheAttempts  int      `json:"unknown_cache_attempts"`
	UnknownCostAttempts   int      `json:"unknown_cost_attempts"`
	TokensIn              int64    `json:"tokens_in"`
	TokensOut             int64    `json:"tokens_out"`
	TokensCached          int64    `json:"tokens_cached"`
	TokensReasoning       int64    `json:"tokens_reasoning"`
	CostMicroUSD          int64    `json:"cost_micro_usd"`
	DurationMS            int64    `json:"duration_ms"`
}

// UsageReport lists attempts and per-day totals for the last Days days.
type UsageReport struct {
	Days     int            `json:"days"`
	Attempts []UsageAttempt `json:"attempts"`
	Totals   []UsageTotal   `json:"totals"`
	Models   []UsageModel   `json:"models"`
}

// WorkOutcome says whether the work of a member on a task was accepted.
type WorkOutcome string

const (
	WorkAccepted    WorkOutcome = "accepted"
	WorkNotAccepted WorkOutcome = "not_accepted"
	// WorkNotCounted is a task that ended for a reason that says nothing about
	// the work: it was cancelled or interrupted, or something else failed.
	WorkNotCounted WorkOutcome = "not_counted"
)

// WorkKind is what a member did in a step.
type WorkKind string

const (
	WorkMade        WorkKind = "work"
	WorkReviewed    WorkKind = "review"
	WorkCoordinated WorkKind = "coordinate"
)

// WorkRuns counts the runs of an agent with one provider and model. An empty
// model is the default of the provider.
type WorkRuns struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	N        int    `json:"n"`
}

// WorkSentBack counts the rounds that somebody asked for again.
type WorkSentBack struct {
	Review int `json:"review"` // by the reviewer
	Person int `json:"person"` // at an approval
	Rules  int `json:"rules"`  // by the approval policy
}

// MemberWork is what one member did in one step of a task that ended.
type MemberWork struct {
	TaskID     string       `json:"task_id"`
	Title      string       `json:"title"`
	Workflow   string       `json:"workflow"`
	Status     TaskStatus   `json:"status"`
	FinishedAt time.Time    `json:"finished_at"`
	Member     string       `json:"member"`
	Role       string       `json:"role"`
	StepID     string       `json:"step_id"`
	Kind       WorkKind     `json:"kind"`
	Outcome    WorkOutcome  `json:"outcome"`
	Runs       []WorkRuns   `json:"runs"`
	Rounds     int          `json:"rounds"` // times that the member finished the step
	SentBack   WorkSentBack `json:"sent_back"`
	// Checked says that a check ran on the work, and CheckFailures how many
	// failed before the first that passed.
	Checked       bool `json:"checked"`
	CheckFailures int  `json:"check_failures"`
	// ReviewsSentBack counts the reviews of this member that asked for changes.
	// Of the reviews that approved, PersonDecided counts the ones on which a
	// person decided, and PersonDisagreed the ones that the person did not approve.
	ReviewsSentBack int   `json:"reviews_sent_back"`
	PersonDecided   int   `json:"person_decided"`
	PersonDisagreed int   `json:"person_disagreed"`
	DurationMS      int64 `json:"duration_ms"`
	// CostMicroUSD is null when a run did not report its cost.
	CostMicroUSD *int64 `json:"cost_micro_usd"`
}

// TeamWork lists what each member did in the tasks that ended in the last Days days.
type TeamWork struct {
	Days int          `json:"days"`
	Work []MemberWork `json:"work"`
}

// StorageStats reports artifact disk usage under the daemon's state directory.
type StorageStats struct {
	TotalBytes     int64 `json:"total_bytes"`
	FileCount      int   `json:"file_count"`
	EligibleBytes  int64 `json:"eligible_bytes"`
	ProtectedBytes int64 `json:"protected_bytes"`
}

// PruneRequest configures a storage prune operation. Zero limits are not applied.
type PruneRequest struct {
	OlderThan string `json:"older_than,omitempty"` // Go duration string such as "720h".
	MaxBytes  int64  `json:"max_bytes,omitempty"`
	DryRun    bool   `json:"dry_run,omitempty"`
}

// PrunedFile describes one artifact file removed (or selected during a dry run).
type PrunedFile struct {
	TaskID string `json:"task_id"`
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
}

// PruneResult summarizes a storage prune operation.
type PruneResult struct {
	DryRun         bool         `json:"dry_run"`
	Pruned         []PrunedFile `json:"pruned"`
	PrunedBytes    int64        `json:"pruned_bytes"`
	PrunedCount    int          `json:"pruned_count"`
	EventsDeleted  int64        `json:"events_deleted"`
	RemainingBytes int64        `json:"remaining_bytes"`
}

// TaskDiff is the workspace diff that Step stored, a patch from the commit the
// task started from. Snapshot is the digest of both, the one an approval
// subject and its evidence name.
type TaskDiff struct {
	Step     string `json:"step"`
	Snapshot string `json:"snapshot"`
	Patch    []byte `json:"patch"` // raw bytes, base64 in JSON; at most 4 MiB
}

// TaskLog kinds.
const (
	LogAgent   = "agent"
	LogCheck   = "check"
	LogLint    = "lint"
	LogDeliver = "deliver"
	LogSetup   = "setup"
	LogTool    = "tool"
)

// MaxLogTail is the most bytes of one log that GET /tasks/{id}/logs returns.
const MaxLogTail = 64 << 10

// TaskLog describes one log file of a task. Round is 1 for the first run of a
// step and grows when the step runs again after a pause. Repair is 0 for the
// original run and N for the Nth repair of a failed check.
type TaskLog struct {
	Step   string    `json:"step"`
	Round  int       `json:"round"`
	Repair int       `json:"repair,omitempty"`
	Kind   string    `json:"kind"` // LogAgent, LogCheck, LogLint, LogDeliver, LogSetup or LogTool
	Size   int64     `json:"size"`
	At     time.Time `json:"at"` // when it was last written
}

// TaskLogList is the logs of a task in the order they were written.
type TaskLogList struct {
	Logs []TaskLog `json:"logs"`
}

// TaskLogText is the end of one log. Truncated is true when the log is longer
// than Text, which starts at a line boundary or, for a line longer than the
// window, at a character.
type TaskLogText struct {
	TaskLog
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// TaskLogOptions selects one log. Without Round or Repair the latest log of
// Step is read. Tail zero means MaxLogTail.
type TaskLogOptions struct {
	Step   string
	Round  int
	Repair *int
	Tail   int
}

// Recovery describes the remaining work and available recovery actions.
type Recovery struct {
	Workspace    string   `json:"workspace,omitempty"`
	HasChanges   *bool    `json:"has_changes"`
	ChangesError string   `json:"changes_error,omitempty"`
	ProcessGroup string   `json:"process_group"`
	Events       []Event  `json:"events"`
	Actions      []string `json:"actions"`
	Reconciled   bool     `json:"reconciled"`
}

// RecoveryResult reports the replacement task or recovered branch, if any.
type RecoveryResult struct {
	Accepted bool   `json:"accepted"`
	TaskID   string `json:"task_id,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty"`
}

// TeamUsage summarizes the last 7 days of usage for a team member's profile.
// A nil field means no attempt reported that value.
type TeamUsage struct {
	TokensIn  *int64 `json:"tokens_in"`
	TokensOut *int64 `json:"tokens_out"`
	// TokensCached counts input tokens served from the provider cache.
	TokensCached *int64 `json:"tokens_cached"`
	CostMicroUSD *int64 `json:"cost_micro_usd"`
}

// TeamAlternate is another provider that a member can use.
type TeamAlternate struct {
	Adapter string `json:"adapter"`
	Model   string `json:"model,omitempty"`
}

// TeamMember describes a member of the active configuration's team roster.
type TeamMember struct {
	Name          string       `json:"name"`
	Role          string       `json:"role"`
	Description   string       `json:"description"`
	Profile       string       `json:"profile"`
	Adapter       string       `json:"adapter"`
	Model         string       `json:"model"`
	Models        []string     `json:"models"`
	ModelStrategy string       `json:"model_strategy,omitempty"`
	ModelState    []ModelQuota `json:"model_state"`
	// Alternates are the other providers that the member can use, in order of
	// preference after Adapter. AdapterStrategy says how they share the work.
	Alternates      []TeamAlternate `json:"alternates,omitempty"`
	AdapterStrategy string          `json:"adapter_strategy,omitempty"`
	Access          string          `json:"access"`
	Network         bool            `json:"network"`
	Tools           []string        `json:"tools"`
	MCP             []string        `json:"mcp"`
	Skills          []string        `json:"skills"`
	Usage7d         TeamUsage       `json:"usage_7d"`
	// MaxParallel is how many role steps the member runs at once.
	MaxParallel int `json:"max_parallel"`
	// Running lists the tasks that hold a place on the member.
	Running []string `json:"running"`
	// Queued lists, in service order, the tasks waiting for the member. A task
	// that may run on any member of its role appears under each of them.
	Queued []string `json:"queued"`
}

// TeamResponse is the JSON body returned by GET /team.
type TeamResponse struct {
	Members []TeamMember `json:"members"`
}

// LimitsReport describes the latest usage readings for the real providers.
type LimitsReport struct {
	Providers []ProviderLimits `json:"providers"`
}

// ProviderLimits contains the status and last good reading of one provider.
type ProviderLimits struct {
	ID      string        `json:"id"`
	State   string        `json:"state"`
	ReadAt  *time.Time    `json:"read_at,omitempty"`
	Plan    string        `json:"plan,omitempty"`
	Windows []LimitWindow `json:"windows"`
}

// LimitWindow shows how much of a provider usage window has been used.
type LimitWindow struct {
	Group       string     `json:"group"`
	Minutes     int        `json:"minutes"`
	UsedPercent float64    `json:"used_percent"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// ProviderReport describes the latest connection checks and active quota pauses.
type ProviderReport struct {
	CheckedAt time.Time  `json:"checked_at"`
	Providers []Provider `json:"providers"`
}

// Provider describes a provider connection and its observed quota state.
type Provider struct {
	ID           string        `json:"id"`
	Installed    bool          `json:"installed"`
	Version      *string       `json:"version"`
	Auth         string        `json:"auth"`
	LoginCommand *string       `json:"login_command"`
	Quota        ProviderQuota `json:"quota"`
	Models       []ModelQuota  `json:"models"`
}

// ModelQuota describes the observed quota for a named model.
type ModelQuota struct {
	Model string `json:"model"`
	ProviderQuota
}

// ProviderQuota describes the active quota pause, if any.
type ProviderQuota struct {
	State       string     `json:"state"`
	ExhaustedAt *time.Time `json:"exhausted_at,omitempty"`
	RenewsAt    *time.Time `json:"renews_at,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

// TaskReport is the audit report of a task and the tasks it launched. A null
// token count is unknown, which is not the same as zero.
type TaskReport struct {
	Task ReportTask `json:"task"`
	// Brief is the task's own brief when it has one. Choices lists the tasks a
	// coordinator launched. Both are omitted for tasks without them.
	Brief   string         `json:"brief,omitempty"`
	Choices []ReportChoice `json:"choices,omitempty"`
	// OmittedChoices counts choices cut from the end of Choices to keep the
	// report under MaxReportBytes.
	OmittedChoices int              `json:"omitted_choices,omitempty"`
	Steps          []ReportStep     `json:"steps"`
	Checks         []ReportCheck    `json:"checks"`
	Repairs        []ReportRepair   `json:"repairs"`
	Handoffs       []ReportHandoff  `json:"handoffs"`
	Actions        []ReportAction   `json:"actions,omitempty"`
	Approvals      []ReportApproval `json:"approvals"`
	// Decisions are the paths that the task took, in order.
	Decisions  []TaskDecision `json:"decisions,omitempty"`
	OutOfScope []ReportNote   `json:"out_of_scope"`
	// Totals covers this task alone. TreeTotals adds every child, recursively.
	Totals     ReportTotals `json:"totals"`
	TreeTotals ReportTotals `json:"tree_totals"`
	Children   []TaskReport `json:"children,omitempty"`
	// DetailOmitted says the report would exceed MaxReportBytes, so this task
	// keeps its row and totals but not its steps, checks or other evidence.
	DetailOmitted bool `json:"detail_omitted,omitempty"`
	// OmittedTasks counts the descendants that are in TreeTotals but not in
	// Children because the tree nests deeper than a report can carry.
	OmittedTasks int `json:"omitted_tasks,omitempty"`
	// Truncated says the report was trimmed to stay under MaxReportBytes: the
	// root carries it whenever anything was cut, and a task whose own detail
	// was cut carries it too.
	Truncated bool `json:"truncated,omitempty"`
}

// MaxReportBytes is the size a serialized report is kept under, half of what the client reads.
const MaxReportBytes = MaxResponseBytes / 2

// ReportTask is the task row of a report.
type ReportTask struct {
	ID       string     `json:"id"`
	Workflow string     `json:"workflow"`
	Summary  string     `json:"summary,omitempty"`
	BoardID  string     `json:"board_id,omitempty"`
	Status   TaskStatus `json:"status"`
	Reason   string     `json:"reason,omitempty"`
	ParentID string     `json:"parent_id,omitempty"`
	Source   string     `json:"source,omitempty"`
	Branch   string     `json:"branch,omitempty"`
	Commit   string     `json:"commit,omitempty"`
	// Handled is true once the operator marked the task handled, with HandledNote.
	Handled     bool   `json:"handled,omitempty"`
	HandledNote string `json:"handled_note,omitempty"`
}

// ReportChoice is a task a coordinator launched.
type ReportChoice struct {
	ID       string `json:"id"`
	Workflow string `json:"workflow"`
	Brief    string `json:"brief,omitempty"`
	Touches  string `json:"touches,omitempty"`
}

// ReportStep is what one agent step consumed. WaitedMS is the time the step
// waited for a team member and is zero for steps without a role.
type ReportStep struct {
	Step         int    `json:"step"`
	StepID       string `json:"step_id"`
	Member       string `json:"member,omitempty"`
	Profile      string `json:"profile"`
	Provider     string `json:"provider"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	WaitedMS     int64  `json:"waited_ms"`
	DurationMS   int64  `json:"duration_ms"`
	TokensIn     *int64 `json:"tokens_in"`
	TokensCached *int64 `json:"tokens_cached"`
	TokensOut    *int64 `json:"tokens_out"`
}

// ReportCheck is one run of the project check that ended the step: Result is
// "failed" or "passed". ScopeResult classifies a failure. Repaired says a
// completed repair followed the failure.
type ReportCheck struct {
	Step        int                 `json:"step"`
	StepID      string              `json:"step_id"`
	Result      string              `json:"result"`
	ExitCode    int                 `json:"exit_code"`
	ScopeResult string              `json:"scope_result,omitempty"`
	Repaired    bool                `json:"repaired"`
	Failures    []ReportTestFailure `json:"failures,omitempty"`
}

// ReportRepair is one automated repair of a step after a failed check. State is
// "completed"; "incomplete" while it runs; "failed" when it started and the
// task ended without finishing it.
// Excerpt is the repair's handoff or report, bounded like ReportHandoff.
type ReportRepair struct {
	Step    int    `json:"step"`
	StepID  string `json:"step_id"`
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	// ScopeResult is the scope classification of the failed check that
	// triggered this repair.
	ScopeResult string `json:"scope_result,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Excerpt     string `json:"excerpt,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
}

// ReportTestFailure names a failed package and its tests.
type ReportTestFailure struct {
	Package string   `json:"package"`
	Tests   []string `json:"tests,omitempty"`
}

// MaxReportExcerptBytes bounds each handoff and report excerpt of a report.
const MaxReportExcerptBytes = 2 << 10

// ReportHandoff is the output of a completed step. Kind is "handoff" for a
// validated typed handoff and "report" for the agent's report text.
type ReportHandoff struct {
	Step      int    `json:"step"`
	StepID    string `json:"step_id"`
	Kind      string `json:"kind"`
	Excerpt   string `json:"excerpt"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ReportAction is an action or external tool step's latest outcome and recorded calls.
type ReportAction struct {
	Step            int                   `json:"step"`
	StepID          string                `json:"step_id"`
	Name            string                `json:"name"`
	Result          string                `json:"result"`
	Reason          string                `json:"reason,omitempty"`
	Output          string                `json:"output,omitempty"`
	OutputTruncated bool                  `json:"output_truncated,omitempty"`
	DecidedBy       *Actor                `json:"decided_by,omitempty"`
	Attempts        []ReportActionAttempt `json:"attempts"`
}

// ReportActionAttempt is one recorded start, with its outcome and bounded data preview.
type ReportActionAttempt struct {
	Result    string `json:"result"`
	Reason    string `json:"reason,omitempty"`
	DecidedBy *Actor `json:"decided_by,omitempty"`
	// Destination is where the call went, without credentials.
	Destination   string `json:"destination,omitempty"`
	Data          string `json:"data,omitempty"`
	DataTruncated bool   `json:"data_truncated,omitempty"`
	Corrected     bool   `json:"corrected,omitempty"`
}

// ReportApproval is one approval gate with its decision.
type ReportApproval struct {
	ID           string        `json:"id"`
	Step         int           `json:"step"`
	State        ApprovalState `json:"state"`
	Revisions    int           `json:"revisions"`
	MaxRevisions int           `json:"max_revisions"`
	Feedback     string        `json:"feedback,omitempty"`
	Reason       string        `json:"reason,omitempty"`
	// DecidedBy is unset while the approval is pending, when it expired, and
	// for decisions recorded before the daemon identified who made them.
	DecidedBy *Actor `json:"decided_by,omitempty"`
}

// ReportNote is an out-of-scope observation: a note an agent recorded that
// starts with "out_of_scope", or the out_of_scope field of a handoff.
type ReportNote struct {
	Step   int    `json:"step"`
	Source string `json:"source"` // "note" or "handoff"
	Text   string `json:"text"`
}

// ReportTotals sums usage and counts. A token total is null when no step of
// the scope reported that count.
type ReportTotals struct {
	Tasks        int    `json:"tasks"`
	Steps        int    `json:"steps"`
	DurationMS   int64  `json:"duration_ms"`
	WaitedMS     int64  `json:"waited_ms"`
	TokensIn     *int64 `json:"tokens_in"`
	TokensCached *int64 `json:"tokens_cached"`
	TokensOut    *int64 `json:"tokens_out"`
	FailedChecks int    `json:"failed_checks"`
	Repairs      int    `json:"repairs"`
	Revisions    int    `json:"revisions"`
}

// ModelsReport lists models advertised by the provider CLIs on the daemon host.
type ModelsReport struct {
	Providers []ProviderModels `json:"providers"`
}

// ProviderModels is a catalog reading, including a state when discovery failed.
type ProviderModels struct {
	ID        string           `json:"id"`
	State     string           `json:"state"`
	CheckedAt time.Time        `json:"checked_at"`
	Models    []AvailableModel `json:"models"`
}

// AvailableModel contains the display metadata of one selectable model.
type AvailableModel struct {
	ID                    string           `json:"id"`
	Name                  string           `json:"name"`
	Description           string           `json:"description,omitempty"`
	ReasoningLevels       []ReasoningLevel `json:"supported_reasoning_levels,omitempty"`
	DefaultReasoningLevel string           `json:"default_reasoning_level,omitempty"`
}

// ReasoningLevel is one setting advertised by the provider for a model.
type ReasoningLevel struct {
	Effort      string `json:"effort"`
	Description string `json:"description,omitempty"`
}
