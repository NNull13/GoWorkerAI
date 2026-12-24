// Package hub coordinates task admission, approvals, and execution.
package hub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Deps supplies the ports and paths used by the hub.
type Deps struct {
	ProviderProbes map[string]func(context.Context) agents.Connection
	ProbeContext   context.Context
	BrokerFactory  BrokerFactory
	NewBroker      func(workflows.Catalog, tools.Auditor) *tools.Broker // For factories that need no attempt identity.
	Store          storage.Store
	Workspace      workspaces.Workspace
	NewAgent       agents.Factory
	Specs          manifest.Adapters
	StateDir       string
	ArtifactsDir   string
	SocketPath     string
	Now            func() time.Time
	GitHubAPI      triggers.GitHubAPI  // Reads GitHub for github triggers; nil uses the gh command.
	MailDialer     triggers.MailDialer // Connects to the server of mail triggers; nil uses TLS.
	// Uncertain says that a process of the previous daemon may still run, so
	// the tasks it left wait for a person instead of going on.
	Uncertain bool
}

// Hub owns the use cases and the task dispatcher for a state directory.
type Hub struct {
	providerMu     sync.Mutex
	providerProbes map[string]func(context.Context) agents.Connection
	probeContext   context.Context
	providerCache  ProviderReport
	providerFlight chan struct{}
	sessionsMu     sync.Mutex
	sessions       map[[32]byte]*attemptBroker
	brokers        map[string]*attemptBroker
	newBroker      BrokerFactory
	db             storage.Store
	ws             workspaces.Workspace
	newAgent       agents.Factory
	specs          manifest.Adapters
	uncertain      bool // see Deps.Uncertain
	stateDir       string
	artifactsDir   string
	socketPath     string
	now            func() time.Time
	githubAPI      triggers.GitHubAPI
	mailDialer     triggers.MailDialer
	polls          triggerPolls
	sourceReads    chan struct{}
	catalogs       catalogMemo
	notify         notifier
	feed           Feed
	members        memberQueue
	checkSlots     checkSlots
	// deliveries lets one delivery at a time into the branches of a repository.
	deliveries checkSlots
	// pending holds the roots with an automatic delivery still ahead.
	pending pendingDeliveries
	// stopping ends when Run stops, and with it the deliveries of API requests.
	stopping context.Context
	stop     context.CancelFunc
	// background tracks automatic deliveries, which outlive their attempt.
	background  sync.WaitGroup
	modelQuotas modelQuotas
	policy      sync.Mutex
	recovery    sync.Mutex
	gitMu       sync.Mutex
	// autonomy keeps an automatic decision and the kill switch apart.
	autonomy sync.RWMutex
	// gates is read-locked while a gate opens and takes its automatic decision.
	gates sync.RWMutex
	// admission keeps a submission from landing between the budget check of
	// the queued tasks and the claim of one.
	admission sync.Mutex
	// budgetNoted holds the held budgets already audited. Only the
	// dispatcher uses it.
	budgetNoted map[string]bool
	// pruneMu keeps one prune at a time, automatic or manual. pruneNext, the
	// time of the next automatic prune, is guarded by it.
	pruneMu   sync.Mutex
	pruneNext time.Time
	runOnce   sync.Once
	ready     chan struct{}
	// maintenanceEvery is the interval between maintenance passes of schedule.
	maintenanceEvery time.Duration
}

// New builds a Hub. ArtifactsDir defaults to the artifacts subdirectory of
// StateDir, and Now defaults to the system clock.
func New(deps Deps) *Hub {
	if deps.ArtifactsDir == "" {
		deps.ArtifactsDir = filepath.Join(deps.StateDir, "artifacts")
	}
	if deps.SocketPath == "" && deps.StateDir != "" {
		deps.SocketPath = client.SocketPath(deps.StateDir)
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	factory := deps.BrokerFactory
	if factory == nil && deps.NewBroker != nil {
		factory = func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker { return deps.NewBroker(c, a) }
	}
	h := &Hub{
		providerProbes: deps.ProviderProbes, probeContext: deps.ProbeContext,
		newBroker: factory, db: deps.Store, ws: deps.Workspace, newAgent: deps.NewAgent, specs: deps.Specs, uncertain: deps.Uncertain,
		stateDir: deps.StateDir, artifactsDir: deps.ArtifactsDir, socketPath: deps.SocketPath, now: deps.Now, githubAPI: deps.GitHubAPI, mailDialer: deps.MailDialer, sourceReads: make(chan struct{}, maxSourceReads),
		sessions: make(map[[32]byte]*attemptBroker), brokers: make(map[string]*attemptBroker),
		notify: notifier{wake: make(chan struct{}, 1)}, ready: make(chan struct{}),
		maintenanceEvery: time.Second,
	}
	h.stopping, h.stop = context.WithCancel(context.Background())
	if h.db != nil {
		if clock, ok := h.db.(interface{ SetClock(func() time.Time) }); ok {
			clock.SetClock(h.now)
		}
		if scoped, ok := h.db.(interface{ SetScopedCommitNotifier(func([]string)) }); ok {
			scoped.SetScopedCommitNotifier(h.feed.signalTasks)
		} else {
			h.db.SetCommitNotifier(h.feed.signal)
		}
	}
	return h
}

// Status returns the durable dispatch state and active configuration.
func (h *Hub) Status(ctx context.Context) (storage.HubStatus, error) {
	return h.db.HubStatus(ctx)
}

// ErrorKind identifies use-case failures that require specific handling by callers.
type ErrorKind uint8

// These kinds distinguish validation failures and conflicts at the hub boundary.
const (
	ExpectRequired ErrorKind = iota + 1
	ConfigInvalid
	RevisionConflict
	AuthorityConfirmation
	InputInvalid
	IdempotencyConflict
	NoActiveConfig
	ReasonRequired
	EvidenceChanged
	PolicyChanged
	FeedbackInvalid
	NoteInvalid
	RevisionLimit
	RailBlocked
	DeliveryFailed
)

// Error classifies a use-case failure while preserving its original error.
// For AuthorityConfirmation, Changes lists the changed authority and Stops
// the unfinished tasks the publication would hold for a repin.
type Error struct {
	Kind    ErrorKind
	Err     error
	Changes []string
	Stops   []string
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Publish validates and activates an immutable revision after checking authority.
func (h *Hub) Publish(ctx context.Context, data []byte, expect string, confirm bool) (tasks.Revision, error) {
	if expect == "" {
		return tasks.Revision{}, &Error{Kind: ExpectRequired, Err: errors.New("provide the expected active revision or none")}
	}
	next, data, err := manifest.ParseSnapshot(data, h.specs)
	if err != nil {
		return tasks.Revision{}, &Error{Kind: ConfigInvalid, Err: err}
	}
	if err := checkSchedules(next, h.now()); err != nil {
		return tasks.Revision{}, &Error{Kind: ConfigInvalid, Err: err}
	}
	h.policy.Lock()
	defer h.policy.Unlock()
	var prior workflows.Catalog
	var changed []string
	active, err := h.db.Active(ctx)
	switch {
	case err == nil:
		if expect == "none" {
			return tasks.Revision{}, &Error{Kind: RevisionConflict, Err: storage.Describe(storage.ErrConflict, "another configuration is published now: look at goworker config show, then apply without --expect to replace it")}
		}
		if active.ID != expect {
			return tasks.Revision{}, &Error{Kind: RevisionConflict, Err: storage.Describe(storage.ErrConflict, "the published configuration is not revision %s: look at goworker config show, then apply without --expect to replace it", expect)}
		}
		prior, err = h.catalog(active)
		if err != nil {
			return tasks.Revision{}, err
		}
		changed = workflows.AuthorityChanges(prior, next)
	case errors.Is(err, storage.ErrNotFound):
		if expect != "none" {
			return tasks.Revision{}, &Error{Kind: RevisionConflict, Err: storage.Describe(storage.ErrConflict, "no configuration is published yet, so revision %s does not exist: apply without --expect", expect)}
		}
		changed = workflows.AuthorityChanges(prior, workflows.Catalog{Triggers: next.Triggers, Webhooks: next.Webhooks})
	default:
		return tasks.Revision{}, err
	}
	if !confirm {
		// Rails stay out of workflow authority, so narrowing them never fails
		// admitted tasks; only widenings need confirmation.
		changed = append(changed, dispatchIncreases(prior, next)...)
		changed = append(changed, workflows.RailsWidened(prior, next)...)
		if len(changed) > 0 {
			slices.Sort(changed)
			stops, err := h.stoppedTasks(ctx, next)
			if err != nil {
				return tasks.Revision{}, err
			}
			message := "authority changed in " + strings.Join(changed, ", ")
			if len(stops) > 0 {
				message += "; tasks " + strings.Join(stops, ", ") + " stop before their changed steps until repinned"
			}
			return tasks.Revision{}, &Error{Kind: AuthorityConfirmation, Err: fmt.Errorf("%s; review the manifest and apply with --yes", message), Changes: changed, Stops: stops}
		}
	}
	revision, err := h.publishCatalog(ctx, expect, data, next)
	if errors.Is(err, storage.ErrConflict) {
		return tasks.Revision{}, &Error{Kind: RevisionConflict, Err: err}
	}
	if err == nil {
		h.pruneMailPasswords(next)
		h.pruneWebhookKeys(next)
		h.notify.signal()
	}
	return revision, err
}

// stoppedTasks lists the unfinished tasks that next would hold for a repin:
// those with a step left to run whose authority differs in next. A step that
// waits on a decision may still run.
func (h *Hub) stoppedTasks(ctx context.Context, next workflows.Catalog) ([]string, error) {
	list, err := h.db.List(ctx)
	if err != nil {
		return nil, err
	}
	var stops []string
	for _, task := range list {
		if task.Status.Terminal() || task.Status == tasks.Cancelling || task.Reason == tasks.PauseConfigChanged {
			continue
		}
		revision, err := h.db.Revision(ctx, task.Revision)
		if err != nil {
			return nil, err
		}
		pinned, err := h.catalog(revision)
		if err != nil {
			return nil, err
		}
		workflow := pinned.Workflows[task.Workflow]
		taken, err := h.taken(ctx, task.ID, workflow)
		if err != nil {
			return nil, err
		}
		for i := task.Step; i < len(workflow.Steps); i++ {
			step := workflow.Steps[i]
			if _, decided := taken[step.ID]; decided || workflow.Route(i, taken) == workflows.RouteSkips {
				continue
			}
			if !workflows.SameStepAuthority(pinned, next, task.Project, task.Workflow, step.ID) {
				stops = append(stops, task.ID)
				break
			}
		}
	}
	return stops, nil
}

func dispatchIncreases(prior, next workflows.Catalog) []string {
	var changed []string
	if next.MaxSlots > max(1, prior.MaxSlots) {
		changed = append(changed, "dispatch/max_slots")
	}
	for id, project := range next.Projects {
		if project.MaxParallel > max(1, prior.Projects[id].MaxParallel) {
			changed = append(changed, "dispatch/project/"+id)
		}
	}
	slices.Sort(changed)
	return changed
}

// maxListedNames is how many names a refusal lists before it counts the rest.
const maxListedNames = 10

// refusedTarget says why req names no workflow that may run in its project.
// Only the operator, whose Source is empty, may read the names of the
// catalog; every other caller gets one text that does not tell a missing
// workflow from a missing project.
func refusedTarget(cfg workflows.Catalog, req storage.Request) error {
	if req.Source != "" {
		return errors.New("workflow or allowed project not found")
	}
	workflow, ok := cfg.Workflows[req.Workflow]
	if !ok {
		return fmt.Errorf("unknown workflow %q; workflows: %s", req.Workflow, nameList(slices.Collect(maps.Keys(cfg.Workflows))))
	}
	if _, ok := cfg.Projects[req.Project]; !ok {
		return fmt.Errorf("unknown project %q; projects: %s", req.Project, nameList(slices.Collect(maps.Keys(cfg.Projects))))
	}
	return fmt.Errorf("workflow %q is not allowed in project %q; projects it allows: %s", req.Workflow, req.Project, nameList(workflow.Projects))
}

// nameList sorts names and writes the first maxListedNames, then how many more.
func nameList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	sorted := slices.Sorted(slices.Values(names))
	if len(sorted) <= maxListedNames {
		return strings.Join(sorted, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(sorted[:maxListedNames], ", "), len(sorted)-maxListedNames)
}

// Submit validates a request against the active catalog or returns its prior admission.
func (h *Hub) Submit(ctx context.Context, req storage.Request) (tasks.Task, bool, error) {
	if req.Workflow == "" || req.Project == "" || len(req.Key) > 128 {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: errors.New("workflow and project are required and key must be at most 128 bytes")}
	}
	if strings.HasPrefix(req.Key, "trig/") && req.Trigger == nil {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: errors.New("trig/ is reserved for trigger request keys")}
	}
	inputs, err := workflows.CanonicalInputs(req.Inputs)
	if err != nil {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: err}
	}
	identity := []any{req.Workflow, req.Project, inputs}
	if req.BaseTaskID != "" {
		identity = append(identity, req.BaseTaskID)
	}
	req.Signature = hashJSON(identity)
	if req.ParentTaskID != "" && req.Key == "" {
		// A retried identical launch from the same parent returns the first child.
		req.Key = "child/" + req.ParentTaskID + "/" + req.Signature[:40]
	}
	if req.Key != "" {
		value, err := h.db.Existing(ctx, req.Key, req.Signature)
		if err == nil {
			return value, true, nil
		}
		if errors.Is(err, storage.ErrConflict) {
			return tasks.Task{}, false, &Error{Kind: IdempotencyConflict, Err: err}
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return tasks.Task{}, false, err
		}
	}
	active, err := h.db.Active(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return tasks.Task{}, false, &Error{Kind: NoActiveConfig, Err: storage.Describe(storage.ErrNotFound, "no configuration is published yet: run goworker config apply goworker.yaml")}
	}
	if err != nil {
		return tasks.Task{}, false, err
	}
	cfg, err := h.catalog(active)
	if err != nil {
		return tasks.Task{}, false, err
	}
	workflow, ok := cfg.Workflows[req.Workflow]
	if !ok || !workflow.AllowsProject(req.Project) {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: refusedTarget(cfg, req)}
	}
	req.Inputs, err = workflow.ValidateInputs(inputs)
	if err != nil {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: err}
	}
	if req.BaseTaskID != "" {
		if err := h.checkBaseTask(ctx, cfg.Projects[req.Project], req); err != nil {
			return tasks.Task{}, false, err
		}
	}
	if err := h.admitRails(ctx, cfg, req); err != nil {
		return tasks.Task{}, false, err
	}
	var value tasks.Task
	if req.ParentTaskID != "" {
		value, err = h.admitAgent(ctx, active.ID, req)
	} else {
		h.admission.Lock()
		value, err = h.db.Submit(ctx, active.ID, req)
		h.admission.Unlock()
	}
	if err == nil {
		h.notify.signal()
	}
	return value, value.Deduplicated, err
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

	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	artifacts := filepath.Join(h.artifactsDir, task.ID)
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

// Cancel durably requests cancellation and signals the owning attempt, if any.
func (h *Hub) Cancel(ctx context.Context, taskID string) error {
	if err := h.db.Cancel(ctx, taskID); err != nil {
		return err
	}
	h.notify.stopTask(taskID)
	h.notify.signal()
	return nil
}

// CancelTree cancels a task and every non-terminal task below it, parents
// first so a launching coordinator stops before its tasks do. It returns the
// IDs it asked to cancel; tasks already finishing or cancelling are skipped.
func (h *Hub) CancelTree(ctx context.Context, taskID string) ([]string, error) {
	cancelled := []string{}
	queue := []string{taskID}
	for seen := map[string]bool{taskID: true}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		task, err := h.db.Get(ctx, id)
		if err != nil {
			return cancelled, err
		}
		if !task.Status.Terminal() && task.Status != tasks.Cancelling {
			switch err := h.Cancel(ctx, id); {
			case err == nil:
				cancelled = append(cancelled, id)
			case !errors.Is(err, storage.ErrConflict): // a conflict means the task finished meanwhile
				return cancelled, err
			}
		}
		children, err := h.db.Children(ctx, id)
		if err != nil {
			return cancelled, err
		}
		for _, child := range children {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return cancelled, nil
}

// MaxPauseReasonBytes bounds the free-text reason of an operator pause.
const MaxPauseReasonBytes = 200

// Pause stops dispatching new work until Resume. Attempts that already hold a
// slot finish; queued, ready and quota-resumed tasks wait. Submissions are
// still queued. Pausing a paused hub keeps the original reason.
func (h *Hub) Pause(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxPauseReasonBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxPauseReasonBytes)}
	}
	h.recovery.Lock()
	defer h.recovery.Unlock()
	return h.db.Pause(ctx, "operator", reason)
}

// PauseAutonomy turns the kill switch on: until ResumeAutonomy the hub takes
// no automatic approval decision, wakes no coordinator, admits no trigger
// item and takes no task an agent submits. What a person asks for still works.
// No automatic decision is in progress once it returns.
func (h *Hub) PauseAutonomy(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxPauseReasonBytes {
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxPauseReasonBytes)}
	}
	h.autonomy.Lock()
	defer h.autonomy.Unlock()
	return h.db.SetAutonomy(ctx, true, storage.Autonomy{By: "operator", Why: reason})
}

// ResumeAutonomy turns the kill switch off. Approvals left pending stay with
// a person.
func (h *Hub) ResumeAutonomy(ctx context.Context) error {
	err := h.db.SetAutonomy(ctx, false, storage.Autonomy{By: "operator"})
	if err == nil {
		h.notify.signal()
	}
	return err
}

// autonomyPaused reports the kill switch. An unreadable state counts as
// paused.
func (h *Hub) autonomyPaused(ctx context.Context) bool {
	status, err := h.db.HubStatus(ctx)
	return err != nil || status.AutonomyPaused != nil
}

// Handle marks a failed, interrupted, or cancelled task handled, or
// dismisses the failed delivery of a succeeded one. It fails with NoteInvalid
// unless note holds 1 to tasks.MaxHandledNoteBytes bytes.
func (h *Hub) Handle(ctx context.Context, taskID, note string) error {
	if len(note) > tasks.MaxHandledNoteBytes {
		return &Error{Kind: NoteInvalid, Err: fmt.Errorf("note is longer than %d bytes", tasks.MaxHandledNoteBytes)}
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return &Error{Kind: NoteInvalid, Err: errors.New("give a note to mark a task handled")}
	}
	deliveries, err := h.db.Deliveries(ctx)
	if err != nil {
		return err
	}
	if deliveries[taskID].Kind == tasks.DeliveryFailed {
		data, err := json.Marshal(map[string]string{"note": note})
		if err != nil {
			return err
		}
		return h.db.RecordTaskEvent(ctx, taskID, tasks.Event{Kind: tasks.TaskHandled, Data: data})
	}
	return h.db.Handle(ctx, taskID, note)
}

// Repin moves a task held for a repin to the active revision and queues it
// again, keeping its workspace, completed steps and provider session. The
// active revision must still run the task's workflow on its project, with the
// completed steps first and in the same order, with the decisions it took as
// they were, and accept its inputs.
func (h *Hub) Repin(ctx context.Context, id string) (tasks.Task, error) {
	h.policy.Lock()
	defer h.policy.Unlock()
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if task.Status != tasks.Paused || task.Reason != tasks.PauseConfigChanged {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and not held for a repin", id, task.Status)
	}
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Task{}, err
	}
	pinned, err := h.catalog(revision)
	if err != nil {
		return tasks.Task{}, err
	}
	active, err := h.db.Active(ctx)
	if err != nil {
		return tasks.Task{}, err
	}
	next, err := h.catalog(active)
	if err != nil {
		return tasks.Task{}, err
	}
	taken, err := h.taken(ctx, id, pinned.Workflows[task.Workflow])
	if err != nil {
		return tasks.Task{}, err
	}
	if err := continues(pinned, next, task, taken); err != nil {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s cannot move to the published configuration: %v", id, err)
	}
	task, err = h.db.Repin(ctx, id, active.ID)
	if err == nil {
		h.notify.signal()
	}
	return task, err
}

// continues reports why next cannot continue task where pinned left it.
func continues(pinned, next workflows.Catalog, task tasks.Task, taken workflows.Taken) error {
	if _, ok := workflows.Authority(next, task.Project, task.Workflow); !ok {
		return fmt.Errorf("workflow %s does not run on project %s", task.Workflow, task.Project)
	}
	workflow := next.Workflows[task.Workflow]
	if !pinned.Workflows[task.Workflow].Continues(workflow, taken, task.Step) {
		return errors.New("the steps it completed changed")
	}
	if _, err := workflow.ValidateInputs(task.Inputs); err != nil {
		return fmt.Errorf("its inputs are invalid: %w", err)
	}
	return nil
}

// Resume lifts the durable pause on dispatch.
func (h *Hub) Resume(ctx context.Context) error {
	return h.ResumeRecovery(ctx, false)
}

// ResumeRecovery resumes dispatch, optionally overriding unresolved interruptions.
func (h *Hub) ResumeRecovery(ctx context.Context, force bool) error {
	h.recovery.Lock()
	defer h.recovery.Unlock()
	if err := h.db.ResumeRecovery(ctx, force); err != nil {
		return err
	}
	h.notify.signal()
	return h.resumeLoginPaused(ctx)
}

func hashJSON(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
