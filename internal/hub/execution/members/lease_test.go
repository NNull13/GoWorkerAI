package members

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestMemberLeaseCoversTheFollowingCheckOnly(t *testing.T) {
	workflow := workflows.Workflow{Steps: []workflows.Step{
		{ID: "implement", Kind: workflows.StepAgent, Role: "implementer"},
		{ID: "implement.check", Kind: workflows.StepCheck},
		{ID: "review", Kind: workflows.StepAgent, Role: "reviewer"},
		{ID: "verify", Kind: workflows.StepCheck},
	}}
	lease := &memberLease{member: "ada", index: 0}
	for index, want := range []bool{true, true, false, false} {
		if got := lease.keeps(workflow, index); got != want {
			t.Errorf("keeps(%d) = %t, want %t", index, got, want)
		}
	}
}
