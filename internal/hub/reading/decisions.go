package reading

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Decisions returns the paths that the task took, in order, and the decision
// that it waits on, or nil.
func (h *Reader) Decisions(ctx context.Context, task tasks.Task) ([]client.TaskDecision, *client.TaskDecision, error) {
	events, err := h.Store.Events(ctx, task.ID, tasks.StepDecided)
	if err != nil {
		return nil, nil, err
	}
	waits := task.Status == tasks.Paused && task.Reason == tasks.PauseDecisionNeeded
	if len(events) == 0 && !waits {
		return nil, nil, nil
	}
	// The labels and the paths to choose from come from the task's own revision.
	// A revision that cannot be read any more leaves them out.
	var workflow workflows.Workflow
	if revision, err := h.Store.Revision(ctx, task.Revision); err == nil {
		if cfg, err := h.Catalogs.Catalog(revision); err == nil {
			workflow, _ = cfg.FindWorkflow(task.Workflow)
		}
	}
	taken := make([]client.TaskDecision, 0, len(events))
	for _, event := range events {
		decision, err := wireDecision(event.Data)
		if err != nil {
			return nil, nil, err
		}
		if step, _, _ := workflow.Step(decision.Step); step.Decision != nil {
			path, _ := step.Decision.Path(decision.Path)
			decision.Label = path.Label
		}
		taken = append(taken, decision)
	}
	if !waits {
		return taken, nil, nil
	}
	record, err := h.History.Question(ctx, task.ID)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, nil, err
	}
	question, err := wireDecision(data)
	if err != nil {
		return nil, nil, err
	}
	if step, _, _ := workflow.Step(question.Step); step.Decision != nil {
		for _, path := range step.Decision.Paths {
			question.Paths = append(question.Paths, client.DecisionPath{Name: path.Name, Label: path.Label, Finish: path.Finish})
		}
	}
	return taken, &question, nil
}

// TryDecision returns the path that a decision step gives for the values, with
// the evaluator that tasks use. It reads and stores nothing.
func TryDecision(step json.RawMessage, values map[string]json.RawMessage) (client.TaskDecision, error) {
	decision, err := manifest.ParseDecision(step)
	if err != nil {
		return client.TaskDecision{}, &fault.Error{Kind: fault.ConfigInvalid, Err: err}
	}
	ruling, err := decision.Try(values)
	if err != nil {
		return client.TaskDecision{}, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	record := evidence.Decision{By: evidence.ByRules, Ruling: ruling}
	switch {
	case ruling.Path == "":
		record.By = ""
	case len(ruling.Missing) > 0:
		record.By = evidence.ByUnknown
	}
	data, err := json.Marshal(record)
	if err != nil {
		return client.TaskDecision{}, err
	}
	tried, err := wireDecision(data)
	if err != nil {
		return client.TaskDecision{}, err
	}
	path, _ := decision.Path(ruling.Path)
	tried.Label = path.Label
	return tried, nil
}

// wireDecision reads the record of a decision, which has the names of the wire
// type.
func wireDecision(data []byte) (client.TaskDecision, error) {
	var decision client.TaskDecision
	if err := json.Unmarshal(data, &decision); err != nil {
		return client.TaskDecision{}, fmt.Errorf("decode a decision: %w", err)
	}
	return decision, nil
}
