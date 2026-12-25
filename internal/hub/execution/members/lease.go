package members

import (
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// memberLease is the member place a task holds for one agent step, kept
// across the step's check and repairs.
type memberLease struct {
	member string
	index  int
}

// keeps reports whether the lease still covers the step at index: the leased
// agent step itself or the check step right after it.
func (l *memberLease) keeps(workflow workflows.Workflow, index int) bool {
	return l.index == index || (l.index == index-1 && workflow.Steps[index].Kind == workflows.StepCheck)
}
