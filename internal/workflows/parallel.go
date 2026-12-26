package workflows

import (
	"strings"
)

// ParallelBranch is a child workflow projected from a branch declaration.
type ParallelBranch struct {
	Name, Label string
	Steps       []Step
}

// FindWorkflow finds a public workflow or a reserved branch projection.
func (c Catalog) FindWorkflow(id string) (Workflow, bool) {
	if !strings.HasPrefix(id, "parallel/") {
		flow, ok := c.Workflows[id]
		return flow, ok
	}
	parts := strings.SplitN(id, "/", 5)
	if len(parts) != 5 {
		return Workflow{}, false
	}
	flow, ok := c.Workflows[parts[1]]
	if !ok {
		return Workflow{}, false
	}
	step, _, ok := flow.Step(parts[2])
	if !ok {
		return Workflow{}, false
	}
	for _, branch := range step.Parallel {
		if branch.Name == parts[3] {
			flow.ID, flow.StartsFrom, flow.Steps = id, "", branch.Steps
			return flow, true
		}
	}
	return Workflow{}, false
}
