package manifest

import (
	"fmt"
	"maps"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	minBranches = 2
	maxBranches = 8

	// crossesBranch refuses a key that sends work back, or reads a verdict, from
	// the other side of the limit of a branch.
	crossesBranch = "%s cannot name step %q, which is on the other side of the limit of a parallel branch"
)

// ParallelBranch holds the steps of one branch of a parallel step.
type ParallelBranch struct {
	Name string `json:"name" yaml:"name"`
	// Label is how a person reads the branch. It grants nothing.
	Label string `json:"label,omitempty" yaml:"label,omitempty"`
	Steps []Step `json:"steps" yaml:"steps"`
}

// normalizeBranches copies the branches in their normal form.
func (s *Step) normalizeBranches() {
	s.Branches = slices.Clone(s.Branches)
	for i := range s.Branches {
		s.Branches[i].Steps = normalizedSteps(s.Branches[i].Steps)
	}
}

// branch returns the steps of one branch of a parallel step. A branch inside a
// path of a decision is as conditional as the path.
func (s flatStep) branch(i int) []flatStep {
	flat := (Workflow{Steps: s.Branches[i].Steps}).flat(indexPath(joinPath(s.path, "branches"), i))
	for j := range flat {
		if flat[j].in == (workflows.Branch{}) {
			flat[j].in = s.in
		}
		flat[j].depth += s.depth
	}
	return flat
}

// withBranches lists the steps that flat does and then those of the branches.
func (w Workflow) withBranches(path string) []flatStep {
	flat := w.flat(path)
	all := slices.Clone(flat)
	for _, step := range flat {
		for i := range step.Branches {
			all = append(all, step.branch(i)...)
		}
	}
	return all
}

// hiddenInBranches says how the steps outside the branches read those inside.
func hiddenInBranches(flat []flatStep) map[string]string {
	hidden := make(map[string]string)
	for _, step := range flat {
		for i := range step.Branches {
			for _, in := range step.branch(i) {
				hidden[in.ID] = fmt.Sprintf("step %q belongs to a parallel branch; use %q after the join", in.ID, step.ID)
			}
		}
	}
	return hidden
}

// unknown says why nothing here can read the step.
func (w ways) unknown(step string) string {
	if why := w.hidden[step]; why != "" {
		return why
	}
	return fmt.Sprintf("unknown step %q", step)
}

// crosses reports whether the limit of a branch is between here and the step.
func (w ways) crosses(step string, first map[string]int) bool {
	at, known := first[step]
	return known && at < w.outer || !known && w.hidden[step] != ""
}

// cover says on which ways after the step one of the kind comes. Without ways,
// other checks report the fault.
func (w ways) cover(covers func(workflows.Step) bool, step string) workflows.Cover {
	_, i, ok := w.flow.Step(step)
	if !ok {
		return workflows.Cover{Every: true, Some: true}
	}
	after, _ := w.flow.Covers(covers)
	return after[i]
}

func isCheck(s workflows.Step) bool { return s.Kind == workflows.StepCheck }

// validateBranchIDs checks what the branches share with the whole workflow: the
// limit of steps, and IDs that no two steps have. Each list of steps checks its
// own ones.
func validateBranchIDs(errs *Errors, flat []flatStep, path string) {
	used := make(map[string]bool)
	use := func(steps []flatStep) {
		for _, s := range steps {
			used[s.ID] = true
			if s.hasImplicitCheck() {
				used[s.ID+implicitCheckSuffix] = true
			}
		}
	}
	use(flat)
	count := len(flat)
	for _, step := range flat {
		for i := range step.Branches {
			steps := step.branch(i)
			count += len(steps)
			for _, s := range steps {
				if s.ID != "" && used[s.ID] {
					errs.add(CodeDuplicateStep, joinPath(s.path, "id"), "step id %q is already used in this workflow", s.ID)
				}
				if id := s.ID + implicitCheckSuffix; s.hasImplicitCheck() && used[id] {
					errs.add(CodeDuplicateStep, joinPath(s.path, "check"), "implicit check step ID %q is already used", id)
				}
			}
			use(steps)
		}
	}
	if count > MaxSteps && len(flat) <= MaxSteps {
		errs.add(CodeTooLarge, path, "%d steps declared with those of the branches, more than %d", count, MaxSteps)
	}
}

// validateParallel checks a parallel step at pos and the steps of its branches.
func (c configDTO) validateParallel(errs *Errors, w Workflow, pos int, at flatStep, order ways) {
	path, s := at.path, at.Step
	forbid(errs, path, "profile", s.Type, s.Profile != "")
	forbid(errs, path, "prompt", s.Type, s.Prompt != "")
	forbid(errs, path, "from", s.Type, len(s.From) > 0)
	forbid(errs, path, "of", s.Type, len(s.Of) > 0)
	if s.OnFailure != "" && s.OnFailure != onFailureStop && s.OnFailure != onFailureContinue {
		errs.add(CodeInvalidValue, joinPath(path, "on_failure"), "on_failure must be stop or continue")
	}
	branchesPath := joinPath(path, "branches")
	if len(s.Branches) < minBranches || len(s.Branches) > maxBranches {
		errs.add(CodeInvalidValue, branchesPath, "a parallel step needs from %d to %d branches", minBranches, maxBranches)
	}
	names := make(map[string]bool, len(s.Branches))
	for i, branch := range s.Branches {
		branchPath := indexPath(branchesPath, i)
		if names[branch.Name] {
			errs.add(CodeInvalidValue, joinPath(branchPath, "name"), "branch %q is declared more than once", branch.Name)
		} else {
			checkID(errs, joinPath(branchPath, "name"), branch.Name)
		}
		names[branch.Name] = true
		if branch.Label != "" {
			checkTeamText(errs, joinPath(branchPath, "label"), branch.Label, maxLabelChars)
		}
		if len(branch.Steps) == 0 {
			errs.add(CodeRequired, joinPath(branchPath, "steps"), "a branch needs at least one step")
			continue
		}
		c.validateBranch(errs, w, pos, at, i, order)
	}
}

// validateBranch checks the steps of a branch like those of a workflow that
// begins with the steps that always run before the parallel step.
func (c configDTO) validateBranch(errs *Errors, w Workflow, pos int, at flatStep, branch int, order ways) {
	hidden := maps.Clone(order.hidden)
	for i := range at.Branches {
		for _, sibling := range at.branch(i) {
			hidden[sibling.ID] = fmt.Sprintf("step %q is in another branch, which this one cannot read", sibling.ID)
		}
	}
	var steps []Step
	var before []workflows.Step
	first := make(map[string]int)
	for i, s := range w.Steps {
		switch {
		case i >= pos:
			hidden[s.ID] = fmt.Sprintf("step %q is not declared before this step", s.ID)
		case s.Type == StepDecision:
			hidden[s.ID] = fmt.Sprintf("step %q is a decision, which has no answer or evidence", s.ID)
		case !order.sure(s.ID, at.ID):
			hidden[s.ID] = fmt.Sprintf("step %q does not always run before %q", s.ID, at.ID)
		default:
			first[s.ID] = len(steps)
			steps = append(steps, s)
			before = append(before, workflows.Step{ID: s.ID, Kind: workflows.StepKind(s.Type)})
		}
	}
	outer := len(steps)
	flat := at.branch(branch)
	for _, s := range flat {
		if i, ok := first[s.ID]; !ok || i < outer {
			first[s.ID] = len(steps)
		}
		steps = append(steps, c.withOutput(s.Step))
	}
	checked := slices.ContainsFunc(w.withBranches(""), func(s flatStep) bool { return s.Type == StepCheck || s.hasImplicitCheck() })

	w.Steps = at.Branches[branch].Steps
	flow := w.domain("", nil)
	flow.Steps = slices.Concat(before, flow.Steps)
	inside := waysOf(flow)
	inside.outer, inside.hidden = outer, hidden
	w.Steps = steps
	for i, s := range flat {
		if s.Type == StepParallel {
			errs.add(CodeInvalidValue, s.path, "a parallel step cannot be inside a branch")
			continue
		}
		c.validateStep(errs, w, outer+i, s, first, inside)
		if _, j, ok := inside.flow.Step(s.ID); ok && !inside.flow.Reachable(j) {
			errs.add(CodeInvalidValue, s.path, "no task reaches step %q, because every path before it finishes the branch", s.ID)
			continue
		}
		if !c.edits(s.Step) {
			continue
		}
		if !inside.cover(workflows.Step.Reviews, s.ID).Every && !order.cover(workflows.Step.Reviews, at.ID).Every {
			errs.add(CodeReviewMissing, s.path, "step %q can change files, and needs an approval after it in its branch, or on every path after %q", s.ID, at.ID)
		}
		if checked && !inside.cover(isCheck, s.ID).Every && !order.cover(isCheck, at.ID).Every {
			errs.add(CodeInvalidValue, s.path, "step %q can change files, and the workflow has checks: it needs one after it in its branch, or on every path after %q", s.ID, at.ID)
		}
	}
}

// branchesEdit reports whether a step in the branches can change files.
func (c configDTO) branchesEdit(s Step) bool {
	return slices.ContainsFunc((Workflow{Steps: []Step{s}}).withBranches(""), func(in flatStep) bool { return c.edits(in.Step) })
}

// parallelWarnings names the limits that make the branches of a workflow run
// one after another.
func parallelWarnings(c workflows.Catalog) []string {
	var warnings []string
	for _, name := range sortedKeys(c.Workflows) {
		flow := c.Workflows[name]
		if !slices.ContainsFunc(flow.Steps, func(s workflows.Step) bool { return s.Kind == workflows.StepParallel }) {
			continue
		}
		if c.MaxSlots <= 1 {
			warnings = append(warnings, fmt.Sprintf("the parallel branches of workflow %s run one after another, because max_slots is 1: raise max_slots to run them together", name))
		}
		for _, project := range flow.Projects {
			if c.Projects[project].MaxParallel <= 1 {
				warnings = append(warnings, fmt.Sprintf("the parallel branches of workflow %s run one after another on project %s, because its max_parallel is 1: raise max_parallel to run them together", name, project))
			}
		}
	}
	return warnings
}
