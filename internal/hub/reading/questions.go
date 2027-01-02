package reading

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Answers returns the questions of the agents of the task that got an answer,
// in order, and the one that the task waits on, or nil.
func (h *Reader) Answers(ctx context.Context, task tasks.Task) ([]client.AgentAnswer, *client.AgentQuestion, error) {
	events, err := h.Store.Events(ctx, task.ID, tasks.QuestionAnswered)
	if err != nil {
		return nil, nil, err
	}
	var answers []client.AgentAnswer
	for _, event := range events {
		answer, err := evidence.ReadAnswer(event)
		if err != nil {
			return nil, nil, err
		}
		var by struct {
			Actor client.Actor `json:"actor"`
		}
		if err := json.Unmarshal(event.Data, &by); err != nil {
			return nil, nil, fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
		answers = append(answers, client.AgentAnswer{AgentQuestion: client.AgentQuestion(answer.Question), Answer: answer.Answer, By: by.Actor, At: event.At})
	}
	open, err := h.openQuestion(ctx, task)
	return answers, open, err
}

// openQuestion returns what the task waits for someone to answer, or nil.
func (h *Reader) openQuestion(ctx context.Context, task tasks.Task) (*client.AgentQuestion, error) {
	if task.Status != tasks.Paused || task.Reason != tasks.PauseAnswerNeeded {
		return nil, nil
	}
	question, err := h.History.AgentQuestion(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	return new(client.AgentQuestion(question)), nil
}

// RequestedBy reports whether source submitted the task or one above it.
func (h *Reader) RequestedBy(ctx context.Context, id, source string) (bool, error) {
	for id != "" {
		task, err := h.Store.Get(ctx, id)
		if err != nil {
			return false, err
		}
		if task.Source == source {
			return true, nil
		}
		id = task.ParentID
	}
	return false, nil
}
