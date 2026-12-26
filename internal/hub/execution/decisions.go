package execution

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// decisionError stops a task at a decision that only a person can take.
type decisionError struct {
	step     string
	question json.RawMessage
}

func (e *decisionError) Error() string {
	return "decision " + e.step + " needs a person, because a value is missing"
}

// pass moves the task over what no agent or command runs: the decision at
// position index, if it is one, and then the steps of the paths not taken. It
// adds the path to those taken and returns the position of the next step.
// The cursor and the events move together, so a crash leaves the decision open
// or taken, never half way.
func (r *TaskRun) pass(ctx context.Context, index int) (int, error) {
	workflow, taken := r.workflow, r.evidence.Taken
	var events []tasks.Event
	next := index
	if step := workflow.Steps[index]; step.Decision != nil && workflow.Route(index, taken) == workflows.RouteRuns {
		record, err := r.decide(ctx, step)
		if err != nil {
			return 0, err
		}
		data, err := record.Data()
		if err != nil {
			return 0, err
		}
		events = append(events, tasks.Event{Kind: tasks.StepDecided, Step: index, Data: data})
		taken[step.ID] = record.Path
		next++
	}
	for ; next < len(workflow.Steps) && workflow.Route(next, taken) == workflows.RouteSkips; next++ {
		data, err := json.Marshal(evidence.Decision{Step: workflow.Steps[next].ID})
		if err != nil {
			return 0, err
		}
		events = append(events, tasks.Event{Kind: tasks.StepSkipped, Step: next, Data: data})
	}
	if len(events) == 0 {
		return 0, fmt.Errorf("step %s depends on a decision that the task did not take", workflow.Steps[index].ID)
	}
	return next, r.Runner.Store.PassSteps(ctx, r.task.ID, r.task.AttemptID, events)
}

// decide returns the path of a decision step. A path that the task took in an
// earlier round stays, whatever the rules give now, so that every round runs the
// same steps. It fails with a *decisionError when only a person can choose.
func (r *TaskRun) decide(ctx context.Context, step workflows.Step) (evidence.Decision, error) {
	kept, again := r.evidence.Taken[step.ID]
	if !again {
		if err := r.require(ctx, step.ID); err != nil {
			return evidence.Decision{}, err
		}
	}
	var files []string
	if step.Decision.Reads(workflows.FilesField) {
		tree := r.Tree
		if r.branch != nil {
			// What the task changed before the branch counts too.
			tree.Base = r.branch.start.Base
		}
		diff, err := tree.Diff(ctx)
		if err != nil {
			return evidence.Decision{}, fmt.Errorf("step %s: read the changed files: %w", step.ID, err)
		}
		// Files that nobody could read are a missing value, not an empty list.
		if change := patch.Parse(diff); !change.Unread {
			files = change.Paths()
		}
	}
	record := evidence.Decision{Step: step.ID, By: evidence.ByRules, Ruling: step.Decision.Rule(step.Decision.Values(r.task.Inputs, r.evidence.Latest, files))}
	switch {
	case again:
		if record.Path != kept {
			record.Now = record.Path
		}
		record.By, record.Path = evidence.ByRound, kept
	case record.Path == "":
		record.By = ""
		question, err := record.Data()
		if err != nil {
			return evidence.Decision{}, err
		}
		return evidence.Decision{}, &decisionError{step: step.ID, question: question}
	case len(record.Missing) > 0:
		record.By = evidence.ByUnknown
	}
	return record, nil
}
