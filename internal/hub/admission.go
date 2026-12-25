package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// reasonPathsDeny is the stable code of a submission refused for declaring a
// denied path.
const reasonPathsDeny = "paths_deny"

// railError says why the rails refuse to admit a submission.
// maxAcceptance bounds the acceptance criteria of a task.
const maxAcceptance = 8000

type railError struct {
	code, detail string
	facts        []string
}

func (e *railError) Error() string { return e.detail }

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
	req.Acceptance = strings.TrimSpace(req.Acceptance)
	if len(req.Acceptance) > maxAcceptance {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: fmt.Errorf("acceptance must be at most %d bytes", maxAcceptance)}
	}
	if req.Acceptance != "" {
		identity = append(identity, map[string]string{"acceptance": req.Acceptance})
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
		if workflow.StartsFrom != "" {
			return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: fmt.Errorf("workflow %q starts from the branch or pull request of its input %q, so it takes no base task", req.Workflow, workflow.StartsFrom)}
		}
		if err := h.checkBaseTask(ctx, cfg.Projects[req.Project], req); err != nil {
			return tasks.Task{}, false, err
		}
	}
	if err := h.admitRails(ctx, cfg, req); err != nil {
		return tasks.Task{}, false, err
	}
	// What a person asks for starts at once; an empty source is the operator.
	req.HoldStart = req.Source != "" && (req.Trigger == nil || req.Trigger.Reason != startedByHand)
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

// maxListedNames is how many names a refusal lists before it counts the rest.
const maxListedNames = 10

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

// admitRails refuses a submission whose editing steps declare a path the
// rails deny. A refused agent submission is audited on its parent; a trigger
// records its own event.
func (h *Hub) admitRails(ctx context.Context, cat workflows.Catalog, req storage.Request) error {
	touch, pattern, denied := risk.DeniedTouch(cat, req.Workflow, req.Project, req.Inputs)
	if !denied {
		return nil
	}
	fact := workflows.RiskFact{Level: workflows.RiskBlock, Rule: "paths.deny", Detail: risk.Clip(touch+" matches "+pattern, risk.MaxDetailBytes)}
	refusal := &railError{
		code:   reasonPathsDeny,
		detail: risk.Clip(fmt.Sprintf("rails block workflow %s on project %s: declared path %q matches paths.deny %q", req.Workflow, req.Project, touch, pattern), maxTriggerDiagnostic),
		facts:  []string{fact.String()},
	}
	h.auditRefusal(ctx, req, map[string]any{"reason": refusal.code, "detail": refusal.detail, "facts": refusal.facts})
	return &Error{Kind: RailBlocked, Err: refusal}
}

// auditRefusal records a refused agent submission on its parent task. A
// submission without a parent has no task to record on.
func (h *Hub) auditRefusal(ctx context.Context, req storage.Request, data map[string]any) {
	if req.ParentTaskID == "" {
		return
	}
	data["workflow"], data["project"] = req.Workflow, req.Project
	raw, err := json.Marshal(data)
	if err == nil {
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = h.db.RecordTaskEvent(auditCtx, req.ParentTaskID, tasks.Event{Kind: tasks.RailBlockedAdmission, Data: raw})
	}
	if err != nil {
		log.Printf("record refused submission of task %s: %v", req.ParentTaskID, err)
	}
}

// admitAgent submits the request of an agent while autonomy runs. It holds the
// autonomy lock, so no child is admitted once PauseAutonomy returned. A
// refusal is audited on the parent with the reason autonomy_paused.
func (h *Hub) admitAgent(ctx context.Context, activeID string, req storage.Request) (tasks.Task, error) {
	h.autonomy.RLock()
	defer h.autonomy.RUnlock()
	if h.autonomyPaused(ctx) {
		err := fmt.Errorf("%w: a person paused it, so stop launching work and return next: wait (or finish)", storage.ErrAutonomyPaused)
		h.auditRefusal(ctx, req, map[string]any{"reason": workflows.CodeAutonomyPaused, "detail": err.Error()})
		return tasks.Task{}, err
	}
	h.admission.Lock()
	defer h.admission.Unlock()
	return h.db.Submit(ctx, activeID, req)
}
