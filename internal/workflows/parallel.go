package workflows

import "strings"

// ParallelBranch holds the steps of one branch of a parallel step.
type ParallelBranch struct {
	Name, Label string
	Steps       []Step
}

// cutBranch splits the reserved workflow name of a branch, which is
// parallel/WORKFLOW/STEP/BRANCH/LABEL. IDs have no slash, so no published
// workflow has such a name and only the label, which nothing looks up, can hold
// more of them.
func cutBranch(id string) (workflow, step, branch string, ok bool) {
	parts := strings.SplitN(id, "/", 5)
	if len(parts) != 5 || parts[0] != "parallel" {
		return "", "", "", false
	}
	return parts[1], parts[2], parts[3], true
}

// FindWorkflow finds a published workflow, or a branch of one by its reserved
// name. A branch keeps the projects, inputs, sessions and rails of its workflow.
// It starts from the work of its parent, so it has no StartsFrom.
func (c Catalog) FindWorkflow(id string) (Workflow, bool) {
	workflow, stepID, name, ok := cutBranch(id)
	if !ok {
		flow, ok := c.Workflows[id]
		return flow, ok
	}
	flow := c.Workflows[workflow]
	step, _, _ := flow.Step(stepID)
	for _, branch := range step.Parallel {
		if branch.Name == name {
			flow.ID, flow.StartsFrom, flow.Steps = id, "", branch.Steps
			return flow, true
		}
	}
	return Workflow{}, false
}

// AllSteps returns the steps of the workflow, each parallel step followed by
// those of its branches. Their positions are not those of a task.
func (w Workflow) AllSteps() []Step {
	var all []Step
	for _, step := range w.Steps {
		all = append(all, step)
		for _, branch := range step.Parallel {
			all = append(all, branch.Steps...)
		}
	}
	return all
}
