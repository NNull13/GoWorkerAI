package manifest

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// unknownWait makes a person choose the path when a missing value leaves the
	// choice open. It is the default.
	unknownWait = "wait"

	// What happens after the steps of a path. Continue is the default.
	thenContinue = "continue"
	thenFinish   = "finish"

	maxLabelChars = 80
)

// StepPath is a path of a decision step. A task takes the first one whose rules
// are met.
type StepPath struct {
	Name string `json:"name" yaml:"name"`
	// Label is how a person reads the path. It grants nothing.
	Label string `json:"label,omitempty" yaml:"label,omitempty"`
	// Match says whether all the rules have to be met, the default, or any.
	Match string       `json:"match,omitempty" yaml:"match,omitempty"`
	Rules []rules.Rule `json:"rules,omitempty" yaml:"rules,omitempty"`
	Steps []Step       `json:"steps,omitempty" yaml:"steps,omitempty"`
	// Then is continue, the default, or finish, which ends the task.
	Then string `json:"then,omitempty" yaml:"then,omitempty"`
}

// StepElse is the path that a task takes when the rules of no other one are met.
type StepElse struct {
	Label string `json:"label,omitempty" yaml:"label,omitempty"`
	Steps []Step `json:"steps,omitempty" yaml:"steps,omitempty"`
	Then  string `json:"then,omitempty" yaml:"then,omitempty"`
}

// paths returns all the paths of a decision step, the else path last, which
// exists even when the manifest leaves it out.
func (s Step) paths() []StepPath {
	last := StepPath{Name: workflows.ElsePath}
	if s.Else != nil {
		last.Label, last.Steps, last.Then = s.Else.Label, s.Else.Steps, s.Else.Then
	}
	return append(slices.Clone(s.Paths), last)
}

// normalizePaths rewrites the default words of a decision to their absence.
func (s *Step) normalizePaths() {
	if s.Unknown == unknownWait {
		s.Unknown = ""
	}
	var paths []StepPath
	for _, path := range s.Paths {
		path.Rules, path.Steps, path.Then = append([]rules.Rule(nil), path.Rules...), normalizedSteps(path.Steps), normalizedThen(path.Then)
		if path.Match == rules.MatchAll {
			path.Match = ""
		}
		paths = append(paths, path)
	}
	s.Paths = paths
	if s.Else == nil {
		return
	}
	last := StepElse{Label: s.Else.Label, Steps: normalizedSteps(s.Else.Steps), Then: normalizedThen(s.Else.Then)}
	s.Else = &last
	if last.Label == "" && last.Then == "" && len(last.Steps) == 0 {
		s.Else = nil
	}
}

func normalizedThen(then string) string {
	if then == thenContinue {
		return ""
	}
	return then
}

// flatStep is a step in the order in which a workflow holds them: the steps of
// a path follow their decision.
type flatStep struct {
	Step
	// path is where the manifest declares the step, for errors.
	path  string
	in    workflows.Branch
	depth int
	// beforeCheck says that a check step comes right after it in the same list.
	beforeCheck bool
}

// flat lists the steps of the workflow with those inside its decisions. path is
// where the manifest declares the workflow.
func (w Workflow) flat(path string) []flatStep {
	var flat []flatStep
	var add func(steps []Step, path string, in workflows.Branch, depth int)
	add = func(steps []Step, path string, in workflows.Branch, depth int) {
		for i, s := range steps {
			at := indexPath(path, i)
			flat = append(flat, flatStep{Step: s, path: at, in: in, depth: depth, beforeCheck: i+1 < len(steps) && steps[i+1].Type == StepCheck})
			if s.Type != StepDecision {
				continue
			}
			for j, p := range s.Paths {
				add(p.Steps, joinPath(indexPath(joinPath(at, "paths"), j), "steps"), workflows.Branch{Decision: s.ID, Path: p.Name}, depth+1)
			}
			if s.Else != nil {
				add(s.Else.Steps, joinPath(at, "else.steps"), workflows.Branch{Decision: s.ID, Path: workflows.ElsePath}, depth+1)
			}
		}
	}
	add(w.Steps, joinPath(path, "steps"), workflows.Branch{}, 0)
	return flat
}

// withBranches visits the public steps and their independently scheduled branches.
func (w Workflow) withBranches(path string) []flatStep {
	flat := w.flat(path)
	all := slices.Clone(flat)
	for _, step := range flat {
		for i, branch := range step.Branches {
			all = append(all, (Workflow{Steps: branch.Steps}).flat(indexPath(joinPath(step.path, "branches"), i))...)
		}
	}
	return all
}

// decision maps a normalized decision step.
func (s Step) decision() *workflows.Decision {
	decision := &workflows.Decision{Unknown: s.Unknown}
	for _, p := range s.paths() {
		decision.Paths = append(decision.Paths, workflows.Path{
			Name: p.Name, Label: p.Label, Finish: p.Then == thenFinish,
			Rules: rules.Set{Match: p.Match, Rules: slices.Clone(p.Rules)},
		})
	}
	return decision
}

// ways answers how workflow steps follow each other. The zero value leaves
// faults in duplicate step and path names to their own validation.
type ways struct{ flow workflows.Workflow }

// sure reports whether every task that runs the step later has run earlier.
func (w ways) sure(earlier, later string) bool {
	return w.ask(earlier, later, w.flow.RunsBefore)
}

// can reports whether some task runs the step earlier and then later.
func (w ways) can(earlier, later string) bool {
	return w.ask(earlier, later, w.flow.CanPrecede)
}

// waysOf returns the ways of a workflow, unless its step IDs
// or path names are not unique, which other checks report.
func waysOf(flow workflows.Workflow) ways {
	if !distinct(flow) {
		return ways{}
	}
	return ways{flow}
}

func distinct(flow workflows.Workflow) bool {
	steps := map[string]bool{"": true}
	for _, step := range flow.Steps {
		if steps[step.ID] {
			return false
		}
		steps[step.ID] = true
		if step.Decision == nil {
			continue
		}
		paths := map[string]bool{"": true}
		for _, path := range step.Decision.Paths {
			if paths[path.Name] {
				return false
			}
			paths[path.Name] = true
		}
	}
	return true
}

func (w ways) ask(earlier, later string, answer func(int, int) bool) bool {
	_, i, known := w.flow.Step(earlier)
	_, j, _ := w.flow.Step(later)
	// Other checks report an unknown step or one that comes later.
	return !known || i >= j || answer(i, j)
}

// validateDecision checks what a decision step declares by itself and the
// fields that its rules read. The steps inside its paths are checked like any
// other.
func validateDecision(errs *Errors, w Workflow, at flatStep, first map[string]int, order ways) {
	if at.depth >= workflows.MaxDecisionDepth {
		errs.add(CodeTooLarge, at.path, "decisions are nested deeper than %d levels", workflows.MaxDecisionDepth)
	}
	validatePaths(errs, at.path, at.Step)
	for i, p := range at.Paths {
		rulesPath := joinPath(indexPath(joinPath(at.path, "paths"), i), "rules")
		for j, rule := range p.Rules {
			validateRule(errs, indexPath(rulesPath, j), w, at.ID, rule, first, order)
		}
	}
}

// ParseDecision reads a decision step on its own, as someone edits it. It checks
// all but what depends on the rest of the workflow, such as whether the steps
// that the rules read exist.
func ParseDecision(data []byte) (workflows.Decision, error) {
	tree, problem := decodeJSON(data, "")
	if problem != nil {
		return workflows.Decision{}, Errors{problem}
	}
	var errs Errors
	checkShape(tree, reflect.TypeFor[Step](), "", &errs)
	if len(errs) > 0 {
		return workflows.Decision{}, errs
	}
	var s Step
	if err := json.Unmarshal(data, &s); err != nil {
		return workflows.Decision{}, newErrors(CodeInvalidType, "", "%v", err)
	}
	s = normalizedSteps([]Step{s})[0]
	if s.Type != StepDecision {
		errs.add(CodeInvalidValue, "type", "step type is %q, want %q", s.Type, StepDecision)
	}
	validatePaths(&errs, "", s)
	for i, p := range s.Paths {
		for j, rule := range p.Rules {
			// Without the workflow nobody knows what the field holds.
			kinds := []rules.Kind{rules.Text, rules.Number, rules.YesNo}
			if !slices.ContainsFunc(kinds, func(kind rules.Kind) bool { return rule.ValidateFor(kind) == nil }) {
				errs.add(CodeInvalidValue, indexPath(joinPath(indexPath("paths", i), "rules"), j), "field %q: nothing can be compared with this value", rule.Field)
			}
		}
	}
	if len(errs) > 0 {
		return workflows.Decision{}, errs
	}
	return *s.decision(), nil
}

// validatePaths checks the names, limits and words of a normalized decision.
func validatePaths(errs *Errors, at string, s Step) {
	pathsPath := joinPath(at, "paths")
	switch {
	case len(s.Paths) == 0:
		errs.add(CodeRequired, pathsPath, "a decision needs at least one path")
	case len(s.Paths) > workflows.MaxPaths:
		errs.add(CodeTooLarge, pathsPath, "%d paths declared, more than %d", len(s.Paths), workflows.MaxPaths)
	}
	names := map[string]bool{workflows.ElsePath: true}
	for i, p := range s.Paths {
		path := indexPath(pathsPath, i)
		namePath := joinPath(path, "name")
		switch {
		case p.Name == "":
			errs.add(CodeRequired, namePath, "a path needs a name")
		case p.Name == workflows.ElsePath || p.Name == unknownWait:
			errs.add(CodeInvalidValue, namePath, "%q is a reserved name", p.Name)
		case names[p.Name]:
			errs.add(CodeInvalidValue, namePath, "path %q is declared more than once", p.Name)
		default:
			checkID(errs, namePath, p.Name)
		}
		names[p.Name] = true
		validatePathEnd(errs, path, p.Label, p.Then)
		if p.Match != "" && p.Match != rules.MatchAny {
			errs.add(CodeInvalidValue, joinPath(path, "match"), "unknown match %q, want %q or %q", p.Match, rules.MatchAll, rules.MatchAny)
		}
		rulesPath := joinPath(path, "rules")
		switch {
		case len(p.Rules) == 0:
			errs.add(CodeRequired, rulesPath, "a path needs at least one rule; steps for the other cases go in else")
		case len(p.Rules) > rules.MaxRules:
			errs.add(CodeTooLarge, rulesPath, "%d rules declared, more than %d", len(p.Rules), rules.MaxRules)
		}
	}
	if s.Else != nil {
		validatePathEnd(errs, joinPath(at, "else"), s.Else.Label, s.Else.Then)
	}
	if s.Unknown != "" && !names[s.Unknown] {
		errs.add(CodeInvalidValue, joinPath(at, "unknown"), "unknown path %q, want %q or a path of the decision", s.Unknown, unknownWait)
	}
}

func validatePathEnd(errs *Errors, path, label, then string) {
	if label != "" {
		checkTeamText(errs, joinPath(path, "label"), label, maxLabelChars)
	}
	if then != "" && then != thenFinish {
		errs.add(CodeInvalidValue, joinPath(path, "then"), "unknown value %q, want %q or %q", then, thenContinue, thenFinish)
	}
}

// validateRule checks that the rule reads something that the task has whenever
// it gets to the decision, and compares it in a way that fits.
func validateRule(errs *Errors, path string, w Workflow, decision string, rule rules.Rule, first map[string]int, order ways) {
	fieldPath := joinPath(path, "field")
	kind, enum := rules.Text, []string(nil)
	if inputName, ok := strings.CutPrefix(rule.Field, workflows.InputField); ok {
		input, declared := w.Inputs[inputName]
		if !declared {
			errs.add(CodeInvalidValue, fieldPath, "the workflow has no input %q", inputName)
			return
		}
		kind, enum = fieldKind(input)
	} else if rule.Field != workflows.FilesField {
		step, name, ok := workflows.CutStepField(rule.Field)
		if !ok {
			errs.add(CodeInvalidValue, fieldPath, "field %q must be %sNAME, STEP.FIELD, or %s", rule.Field, workflows.InputField, workflows.FilesField)
			return
		}
		i, known := first[step]
		switch {
		case !known:
			if join := parallelJoinFor(w, step); join != "" {
				errs.add(CodeUnknownStep, fieldPath, "step %q belongs to a parallel branch; use %q after the join", step, join)
			} else {
				errs.add(CodeUnknownStep, fieldPath, "unknown step %q", step)
			}
			return
		case i >= first[decision]:
			errs.add(CodeForwardRef, fieldPath, "step %q is not declared before this decision", step)
			return
		case w.Steps[i].Output == nil:
			errs.add(CodeInvalidValue, fieldPath, "step %q has no output", step)
			return
		case !order.sure(step, decision):
			errs.add(CodeInvalidValue, fieldPath, "step %q does not always run before this decision, so its answer may not exist", step)
			return
		}
		fields := w.Steps[i].Output.Fields
		j := slices.IndexFunc(fields, func(f OutputField) bool { return f.Name == name })
		if j < 0 {
			errs.add(CodeInvalidValue, fieldPath, "the output of step %q has no field %q", step, name)
			return
		}
		if fields[j].Type == string(workflows.InputList) {
			errs.add(CodeInvalidValue, fieldPath, "a decision cannot read a list")
			return
		}
		kind, enum = fieldKind(fields[j].input())
	}
	if err := rule.ValidateFor(kind); err != nil {
		errs.add(CodeInvalidValue, path, "field %q: %v", rule.Field, err)
		return
	}
	if kind != rules.Choice {
		return
	}
	// Rules ignore case, so a value has to name one choice and no other.
	named := 0
	for _, choice := range enum {
		if strings.EqualFold(choice, rule.Value) {
			named++
		}
	}
	switch named {
	case 1:
	case 0:
		errs.add(CodeInvalidValue, joinPath(path, "value"), "%q is not one of the values of field %q", rule.Value, rule.Field)
	default:
		errs.add(CodeInvalidValue, joinPath(path, "value"), "field %q has several values that differ from %q only in case", rule.Field, rule.Value)
	}
}

// fieldKind returns how a rule compares an input or a field of an output.
func fieldKind(in Input) (rules.Kind, []string) {
	switch {
	case in.Type == InputInteger || in.Type == InputDecimal:
		return rules.Number, nil
	case in.Type == InputBoolean:
		return rules.YesNo, nil
	case len(in.Enum) > 0:
		return rules.Choice, in.Enum
	default:
		return rules.Text, nil
	}
}

// validateWays checks what a decision could take away from a workflow: a step
// that no task reaches, the review of a change, or its check. It reads every
// way once, whatever the approval policy.
func (c configDTO) validateWays(errs *Errors, flat []flatStep, order ways) {
	approvals, _ := order.flow.Covers(func(s workflows.Step) bool { return s.Kind == workflows.StepApproval })
	checks, _ := order.flow.Covers(func(s workflows.Step) bool { return s.Kind == workflows.StepCheck })
	for _, at := range flat {
		_, i, _ := order.flow.Step(at.ID)
		if !order.flow.Reachable(i) {
			errs.add(CodeInvalidValue, at.path, "no task reaches step %q, because every path before it finishes the task", at.ID)
			continue
		}
		if !c.edits(at.Step) {
			continue
		}
		if !approvals[i].Every {
			errs.add(CodeReviewMissing, at.path, "step %q can change files, and a path after it reaches the end of the task without an approval", at.ID)
		}
		if checks[i].Some && !checks[i].Every {
			errs.add(CodeInvalidValue, at.path, "step %q can change files, and only some of the paths after it check them; put a check before the decision or in all of its paths", at.ID)
		}
	}
}

// edits reports whether the step can run with a profile that can edit.
func (c configDTO) edits(s Step) bool {
	return s.Type == StepAgent && slices.ContainsFunc(c.stepCandidates(s), func(candidate stepCandidate) bool {
		return workflows.CanEdit(c.Profiles[candidate.profile].Access)
	})
}

// endsReviewed reports whether an approval is the last step of every way
// through the workflow. Steps with other errors count as reviewed.
func (w Workflow) endsReviewed() bool {
	flow := w.domain("", nil)
	if flow.Decides() && !distinct(flow) {
		return true
	}
	after, whole := flow.Covers(func(s workflows.Step) bool { return s.Kind == workflows.StepApproval })
	for i, step := range flow.Steps {
		if (step.Kind == workflows.StepAgent || step.Kind == workflows.StepCheck) && !after[i].Every {
			return false
		}
	}
	return whole.Every
}
