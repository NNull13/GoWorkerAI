// Package intake decides which tasks enter: their inputs, the task they build on and
// whether they wait for a person before they start.
package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Intake admits tasks from people, agents, workflow steps and triggers.
type Intake struct {
	Store      storage.Store
	Workspaces workspaces.Workspace
	Notify     *signals.Notifier
	Catalogs   *catalogs.Catalogs
	Switch     *autonomy.Switch
	// AdmissionLock is the one that the budgets hold while they claim a task.
	AdmissionLock *sync.Mutex
	PolicyLock    *sync.Mutex
	// sends is held from the moment the limits of a parent are checked until all
	// that it launches is admitted. A cancellation does not wait for it.
	sends sync.Mutex
}

// ReasonPathsDeny is the stable code of a submission refused for declaring a
// denied path.
const ReasonPathsDeny = "paths_deny"

// RailError says why the rails refuse to admit a submission.
// MaxAcceptance bounds the acceptance criteria of a task.
const MaxAcceptance = 8000

// RailError says which rail refused a request.
type RailError struct {
	Code, Detail string
	Facts        []string
}

func (e *RailError) Error() string { return e.Detail }

// Submit validates a request against the active catalog or returns its prior admission.
func (h *Intake) Submit(ctx context.Context, req storage.Request) (tasks.Task, bool, error) {
	if tasks.IsParallelWorkflow(req.Workflow) || strings.Contains(req.Workflow, " \u00b7 ") {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("a parallel branch cannot be submitted on its own; submit its parent workflow")}
	}
	if req.Workflow == "" || len(req.Key) > 128 {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("workflow is required and key must be at most 128 bytes")}
	}
	if req.Project == "" {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("specify a project, or connect one before submitting a task")}
	}
	if strings.HasPrefix(req.Key, "trig/") && req.Trigger == nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("trig/ is reserved for trigger request keys")}
	}
	if strings.HasPrefix(req.Key, childKeys) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New(childKeys + " is reserved for the request keys of tasks that another task launches")}
	}
	if strings.HasPrefix(req.Key, branchKeys) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New(branchKeys + " is reserved for the request keys of parallel branches")}
	}
	if strings.HasPrefix(req.Key, resolveKeys) && req.Resolve == nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New(resolveKeys + " is reserved for the request keys of conflict resolutions")}
	}
	inputs, err := workflows.CanonicalInputs(req.Inputs)
	if err != nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	req.Inputs = inputs
	if err := identify(&req); err != nil {
		return tasks.Task{}, false, err
	}
	// A copy would claim a merge that its workspace does not have.
	if req.BaseTaskID != "" && req.Resolve == nil && strings.HasPrefix(req.Acceptance, tasks.ResolutionStart) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("a conflict resolution cannot be submitted again; run goworker resolve %s", req.BaseTaskID)}
	}
	if req.Key != "" {
		value, err := h.Store.Existing(ctx, req.Key, req.Signature)
		if err == nil && req.Mailbox && value.ParentID == req.ParentTaskID && !value.Status.Terminal() {
			// From now on the coordinator waits for the task that it asked for,
			// even if an earlier step sent it without waiting.
			value, err = h.Store.Submit(ctx, value.Revision, req)
		}
		if err == nil {
			return value, true, nil
		}
		if errors.Is(err, storage.ErrConflict) {
			return tasks.Task{}, false, &fault.Error{Kind: fault.IdempotencyConflict, Err: err}
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return tasks.Task{}, false, err
		}
	}
	active, err := h.Store.Active(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.NoActiveConfig, Err: storage.Describe(storage.ErrNotFound, "no configuration is published yet: run goworker config apply goworker.yaml")}
	}
	if err != nil {
		return tasks.Task{}, false, err
	}
	cfg, err := h.Catalogs.Catalog(active)
	if err != nil {
		return tasks.Task{}, false, err
	}
	workflow, ok := cfg.Workflows[req.Workflow]
	if !ok || !workflow.AllowsProject(req.Project) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: refusedTarget(cfg, req)}
	}
	req.Inputs, err = workflow.ValidateInputs(inputs)
	if err != nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	if req.BaseTaskID != "" {
		if workflow.StartsFrom != "" && req.Resolve == nil {
			return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("workflow %q starts from the branch or pull request of its input %q, so it takes no base task", req.Workflow, workflow.StartsFrom)}
		}
		if err := h.checkBaseTask(ctx, cfg.Projects[req.Project], req); err != nil {
			return tasks.Task{}, false, err
		}
	}
	if err := h.admitRails(ctx, cfg, req); err != nil {
		return tasks.Task{}, false, err
	}
	if req.ParentTaskID == "" && coordinates(workflow) && h.Switch.AutonomyPaused(ctx) {
		return tasks.Task{}, false, storage.Describe(storage.ErrAutonomyPaused, "autonomy is paused, so workflow %s could not launch its tasks: resume it with goworker autonomy resume and submit again", req.Workflow)
	}
	// What a person asks for starts at once; an empty source is the operator.
	req.HoldStart = req.Source != "" && (req.Trigger == nil || req.Trigger.Reason != StartedByHand)
	var value tasks.Task
	if req.ParentTaskID != "" {
		value, err = h.admitAgent(ctx, active.ID, req)
	} else {
		h.AdmissionLock.Lock()
		value, err = h.Store.Submit(ctx, active.ID, req)
		h.AdmissionLock.Unlock()
	}
	if err == nil {
		h.Notify.Signal()
	}
	return value, value.Deduplicated, err
}

// coordinates reports whether the workflow has a step that launches tasks and waits for them.
// While autonomy is paused, it would spend its turn and end with nothing done.
func coordinates(workflow workflows.Workflow) bool {
	return slices.ContainsFunc(workflow.Steps, func(step workflows.Step) bool { return step.Wake != nil })
}

// resolveKeys starts the request keys of the tasks that resolve a conflict.
const resolveKeys = "resolve/"

// childKeys starts the request keys of the tasks that another task launches.
const childKeys = "child/"

// identify gives an admission the same signature in preflight and on submit.
func identify(req *storage.Request) error {
	identity := []any{req.Workflow, req.Project, req.Inputs}
	if req.BaseTaskID != "" {
		identity = append(identity, req.BaseTaskID)
	}
	req.Acceptance = strings.TrimSpace(req.Acceptance)
	if len(req.Acceptance) > MaxAcceptance {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("acceptance must be at most %d bytes", MaxAcceptance)}
	}
	if req.Acceptance != "" {
		identity = append(identity, map[string]string{"acceptance": req.Acceptance})
	}
	req.Signature = evidence.Digest(identity)
	if req.ParentTaskID != "" && req.Key == "" {
		// A retried identical launch from the same parent returns the first child.
		req.Key = childKeys + req.ParentTaskID + "/" + req.Signature[:40]
	}
	return nil
}

// admitRails refuses a submission whose editing steps declare a path the
// rails deny. A refused agent submission is audited on its parent; a trigger
// records its own event.
func (h *Intake) admitRails(ctx context.Context, cat workflows.Catalog, req storage.Request) error {
	touch, pattern, denied := risk.DeniedTouch(cat, req.Workflow, req.Project, req.Inputs)
	if !denied {
		return nil
	}
	fact := workflows.RiskFact{Level: workflows.RiskBlock, Rule: "paths.deny", Detail: risk.Clip(touch+" matches "+pattern, risk.MaxDetailBytes)}
	refusal := &RailError{
		Code:   ReasonPathsDeny,
		Detail: risk.Clip(fmt.Sprintf("rails block workflow %s on project %s: declared path %q matches paths.deny %q", req.Workflow, req.Project, touch, pattern), MaxTriggerDiagnostic),
		Facts:  []string{fact.String()},
	}
	h.auditRefusal(ctx, req, map[string]any{"reason": refusal.Code, "detail": refusal.Detail, "facts": refusal.Facts})
	return &fault.Error{Kind: fault.RailBlocked, Err: refusal}
}

// auditRefusal records a refused agent submission on its parent task. A
// submission without a parent has no task to record on.
func (h *Intake) auditRefusal(ctx context.Context, req storage.Request, data map[string]any) {
	if req.ParentTaskID == "" {
		return
	}
	data["workflow"], data["project"] = req.Workflow, req.Project
	raw, err := json.Marshal(data)
	if err == nil {
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = h.Store.RecordTaskEvent(auditCtx, req.ParentTaskID, tasks.Event{Kind: tasks.RailBlockedAdmission, Data: raw})
	}
	if err != nil {
		log.Printf("record refused submission of task %s: %v", req.ParentTaskID, err)
	}
}

// admitAgent submits the request of an agent while autonomy runs. It holds the
// autonomy lock, so no child is admitted once PauseAutonomy returned. A
// refusal is audited on the parent with the reason autonomy_paused.
func (h *Intake) admitAgent(ctx context.Context, activeID string, req storage.Request) (tasks.Task, error) {
	h.sends.Lock()
	defer h.sends.Unlock()
	h.Switch.Lock.RLock()
	defer h.Switch.Lock.RUnlock()
	if h.Switch.AutonomyPaused(ctx) {
		err := fmt.Errorf("%w: a person paused it, so stop launching work and return next: wait (or finish)", storage.ErrAutonomyPaused)
		h.auditRefusal(ctx, req, map[string]any{"reason": workflows.CodeAutonomyPaused, "detail": err.Error()})
		return tasks.Task{}, err
	}
	h.AdmissionLock.Lock()
	defer h.AdmissionLock.Unlock()
	return h.Store.Submit(ctx, activeID, req)
}

// MaxTriggerDiagnostic bounds last_error and the reason of trigger events.
const MaxTriggerDiagnostic = 300

// StartedByHand is the reason of an admission that a person asked for.
const StartedByHand = "by_hand"
