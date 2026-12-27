package evidence

import (
	"encoding/json"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Round is what a coordinator's restored events say about its
// current turn. Mailbox entries are read separately, bounded by the wakes.
type Round struct {
	// Wake is the one-based number of the wake that readied this turn; zero
	// before the first wake.
	Wake int
	// Notes is the last notes field the coordinator handed off when it parked.
	Notes string
	// Through holds the mailbox sequences consumed by the previous and the latest wake.
	Through [2]int64
}

// RoundKinds are the events restore reads for a coordinator round.
var RoundKinds = []tasks.EventKind{tasks.CoordinatorWoken, tasks.EventKind(tasks.Waiting)}

// Observe folds one restored coordinator event into the round.
func (r *Round) Observe(event tasks.Event) {
	switch event.Kind {
	case tasks.CoordinatorWoken:
		var data struct {
			ThroughSeq int64 `json:"through_seq"`
			N          int   `json:"n"`
		}
		if json.Unmarshal(event.Data, &data) == nil {
			r.Through = [2]int64{r.Through[1], data.ThroughSeq}
			r.Wake = data.N
		}
	case tasks.EventKind(tasks.Waiting):
		var data struct {
			Handoff map[string]any `json:"handoff"`
		}
		if json.Unmarshal(event.Data, &data) == nil {
			r.Notes, _ = data.Handoff[workflows.WakeNotesField].(string)
		}
	}
}
