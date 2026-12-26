package execution

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// restore rebuilds what the earlier attempts of a task left.
func (h *Runner) restore(ctx context.Context, id string, workflow workflows.Workflow) (*pastRun, error) {
	kinds := append([]tasks.EventKind{tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptCompleted,
		tasks.ApprovalApproved, tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.ReviewRevise, tasks.EventKind(tasks.Paused), tasks.EventKind(tasks.Ready), tasks.TaskRepinned,
		tasks.StepDecided, tasks.StepSkipped, tasks.ToolStarted}, evidence.RoundKinds...)
	events, err := h.Store.Events(ctx, id, kinds...)
	if err != nil {
		return nil, err
	}
	past := &pastRun{hub: h, workflow: workflow,
		evidence: evidence.Results{Latest: make(map[string]workflows.StepEvidence), Taken: make(workflows.Taken)}}
	for _, event := range events {
		if err := past.observe(ctx, event); err != nil {
			return nil, err
		}
	}
	return past, nil
}
