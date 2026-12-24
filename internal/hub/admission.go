package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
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
type railError struct {
	code, detail string
	facts        []string
}

func (e *railError) Error() string { return e.detail }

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
