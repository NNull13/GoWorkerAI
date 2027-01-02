package evidence

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// MaxQuestions is how many questions the agents of one task can ask. A task that
// still lacks something after them has to end and say so.
const MaxQuestions = 5

// Question is what an agent asks whoever requested the task. Number counts the
// questions of the task from 1.
type Question struct {
	Number int    `json:"number"`
	Step   string `json:"step"`
	Text   string `json:"text"`
}

// Answer is the data of a question_answered event.
type Answer struct {
	Question
	Answer string `json:"answer"`
}

// AgentQuestion returns what an agent asked when the task last paused.
func (h *History) AgentQuestion(ctx context.Context, id string) (Question, error) {
	paused, err := h.lastPause(ctx, id)
	return paused.Question, err
}

// ReadAnswer decodes a question_answered event.
func ReadAnswer(event tasks.Event) (Answer, error) {
	var answer Answer
	if err := json.Unmarshal(event.Data, &answer); err != nil {
		return Answer{}, fmt.Errorf("decode %s event: %w", event.Kind, err)
	}
	return answer, nil
}
