package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// AnswerQuestion gives a task the answer to question number, which one of its
// agents asked, and readies the task at the same step. It fails with
// storage.ErrConflict when the task does not wait for that answer.
func (h *Approvals) AnswerQuestion(ctx context.Context, id string, number int, answer string) (tasks.Task, error) {
	answer = strings.TrimSpace(answer)
	if answer == "" || !utf8.ValidString(answer) {
		return tasks.Task{}, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("the answer must be text")}
	}
	if len(answer) > client.MaxAnswerBytes {
		return tasks.Task{}, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("the answer has %d bytes, over the limit of %d", len(answer), client.MaxAnswerBytes)}
	}
	question, err := h.History.AgentQuestion(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	data, err := json.Marshal(evidence.Answer{Question: question, Answer: answer})
	if err != nil {
		return tasks.Task{}, err
	}
	// The store checks that the task still waits for the answer to this question.
	if err := h.Store.AnswerQuestion(ctx, id, number, data); err != nil {
		return tasks.Task{}, err
	}
	h.Notify.Signal()
	return h.Store.Get(ctx, id)
}

// ChoosePath takes a path, for a person, at the decision that a task waits on
// because a value is missing, and readies the task. No automatic decision calls
// it. It fails with storage.ErrConflict when the task does not wait on that
// decision, and with InputInvalid when the decision has no such path.
func (h *Approvals) ChoosePath(ctx context.Context, id, decision, path string) (tasks.Task, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if task.Status != tasks.Paused || task.Reason != tasks.PauseDecisionNeeded {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and does not wait for a path", id, task.Status)
	}
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Task{}, err
	}
	cfg, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return tasks.Task{}, err
	}
	steps := cfg.TaskWorkflow(task.Project, task.Workflow).Steps
	if task.Step >= len(steps) || steps[task.Step].Decision == nil {
		return tasks.Task{}, fmt.Errorf("task %s waits for a path at a step that is not a decision", id)
	}
	step := steps[task.Step]
	if step.ID != decision {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s waits on decision %q, not on %q", id, step.ID, decision)
	}
	if _, ok := step.Decision.Path(path); !ok {
		names := make([]string, len(step.Decision.Paths))
		for i, p := range step.Decision.Paths {
			names[i] = p.Name
		}
		return tasks.Task{}, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("decision %q has no path %q; it has %s", decision, path, strings.Join(names, ", "))}
	}
	record, err := h.History.Question(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	record.Step, record.By, record.Path = step.ID, evidence.ByPerson, path
	data, err := record.Data()
	if err != nil {
		return tasks.Task{}, err
	}
	if err := h.Store.ChoosePath(ctx, id, tasks.Event{Kind: tasks.StepDecided, Step: task.Step, Data: data}); err != nil {
		return tasks.Task{}, err
	}
	h.Notify.Signal()
	return h.Store.Get(ctx, id)
}
