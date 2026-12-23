package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// reasonPathsDeny is the stable code of a submission refused for declaring a
// denied path.
const reasonPathsDeny = "paths_deny"

// railRefusal says why the rails refuse to admit a submission.
type railRefusal struct {
	code, detail string
	facts        []string
}

func (e *railRefusal) Error() string { return e.detail }

// admitRails refuses a submission whose editing steps declare a path the
// rails deny. A refused agent submission is audited on its parent; a trigger
// records its own event.
func (h *Hub) admitRails(ctx context.Context, cat workflows.Catalog, req storage.Request) error {
	touch, pattern, denied := deniedTouch(cat, req)
	if !denied {
		return nil
	}
	fact := workflows.RiskFact{Level: workflows.RiskBlock, Rule: "paths.deny", Detail: clip(touch+" matches "+pattern, maxRiskDetailBytes)}
	refusal := &railRefusal{
		code:   reasonPathsDeny,
		detail: clip(fmt.Sprintf("rails block workflow %s on project %s: declared path %q matches paths.deny %q", req.Workflow, req.Project, touch, pattern), maxTriggerDiagnostic),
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

// deniedTouch returns the first path an editing agent step of the request
// declares that a deny pattern of the effective rails matches.
func deniedTouch(cat workflows.Catalog, req storage.Request) (touch, pattern string, denied bool) {
	rails := workflows.EffectiveRails(cat, req.Project, req.Workflow)
	for _, step := range cat.Workflows[req.Workflow].Steps {
		if step.Kind != workflows.StepAgent || !slices.ContainsFunc(stepProfiles(cat, step), func(name string) bool {
			return editCapable(cat.Profiles[name].Access)
		}) {
			continue
		}
		for _, declared := range step.Context.ResolveTouches(req.Inputs) {
			if pattern, ok := firstMatch(rails.Paths.Deny, strings.TrimSuffix(declared, "/")); ok {
				return declared, pattern, true
			}
		}
	}
	return "", "", false
}

// stepProfiles lists the profiles that may run an agent step: its own, or
// those of the members of its role.
func stepProfiles(cat workflows.Catalog, step workflows.Step) []string {
	if step.Role == "" {
		return []string{step.Profile}
	}
	var profiles []string
	for _, member := range cat.Team {
		if member.Role == step.Role {
			profiles = append(profiles, member.Profile)
		}
	}
	return profiles
}
