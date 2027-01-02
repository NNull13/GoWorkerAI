package evidence

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxDecisionBytes bounds the record of a decision in an event.
const maxDecisionBytes = 32 << 10

// Who gave a decision its path.
const (
	// ByRules says that the rules of the path were met, or those of no other one.
	ByRules = "rules"
	// ByUnknown says that a value was missing and the flow names the path for that.
	ByUnknown = "unknown"
	// ByPerson says that a value was missing and a person chose.
	ByPerson = "person"
	// ByRound says that an earlier round took the path and this one keeps it.
	ByRound = "kept"
)

// Decision is the data of a step_decided event. The question of a paused
// event is one without a path.
type Decision struct {
	Step string `json:"step"`
	By   string `json:"by,omitempty"`
	workflows.Ruling
	// Now is the path that the rules give in a later round when it is not the
	// one that the task keeps.
	Now string `json:"now,omitempty"`
}

// Data encodes the record. It drops the readings of the first paths when they
// do not fit, since the last ones explain the path.
func (r Decision) Data() (json.RawMessage, error) {
	for {
		data, err := json.Marshal(r)
		if err != nil || len(data) <= maxDecisionBytes || len(r.Readings) == 0 {
			return data, err
		}
		r.Readings = r.Readings[1:]
	}
}

// Taken returns the paths that the task took so far.
func (h *History) Taken(ctx context.Context, id string, workflow workflows.Workflow) (workflows.Taken, error) {
	if !workflow.Decides() {
		return nil, nil
	}
	events, err := h.Store.Events(ctx, id, tasks.StepDecided)
	if err != nil {
		return nil, err
	}
	taken := workflows.Taken{}
	for _, event := range events {
		if err := KeepPath(taken, event); err != nil {
			return nil, err
		}
	}
	return taken, nil
}

// KeepPath adds the path of a step_decided event. The events of later rounds
// repeat it.
func KeepPath(taken workflows.Taken, event tasks.Event) error {
	var record Decision
	if err := json.Unmarshal(event.Data, &record); err != nil {
		return fmt.Errorf("decode %s event: %w", event.Kind, err)
	}
	taken[record.Step] = record.Path
	return nil
}

// Question returns the decision that was open when the task last paused.
func (h *History) Question(ctx context.Context, id string) (Decision, error) {
	paused, err := h.lastPause(ctx, id)
	return paused.Decision, err
}

// pause is what the event of a pause that waits for someone says.
type pause struct {
	Decision Decision `json:"decision"`
	Question Question `json:"question"`
}

func (h *History) lastPause(ctx context.Context, id string) (pause, error) {
	events, err := h.Store.Events(ctx, id, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) == 0 {
		return pause{}, err
	}
	var data pause
	if err := json.Unmarshal(events[len(events)-1].Data, &data); err != nil {
		return pause{}, fmt.Errorf("decode the question of task %s: %w", id, err)
	}
	return data, nil
}
