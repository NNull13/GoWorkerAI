package manifest

import (
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// StepRework sends an earlier agent step back for another round when the
// declaring agent step's handoff field equals a value.
type StepRework struct {
	// Step names the earlier edit-capable agent step that runs again.
	Step string `json:"step" yaml:"step"`
	// When is the handoff condition that asks for another round.
	When *ReworkWhen `json:"when" yaml:"when"`
	// MaxRounds bounds the rounds of the step, from 1 to 5 (default 2).
	MaxRounds *int `json:"max_rounds,omitempty" yaml:"max_rounds,omitempty"`
}

// ReworkWhen names a string enum field of the step's output and the value
// that asks for another round.
type ReworkWhen struct {
	Field  string `json:"field" yaml:"field"`
	Equals string `json:"equals" yaml:"equals"`
}

func (r StepRework) normalized() StepRework {
	n := StepRework{Step: r.Step}
	if r.When != nil {
		n.When = &ReworkWhen{Field: r.When.Field, Equals: r.When.Equals}
	}
	rounds := workflows.DefaultReworkRounds
	if r.MaxRounds != nil {
		rounds = *r.MaxRounds
	}
	n.MaxRounds = &rounds
	return n
}

// validateRework checks a normalized rework block on step s at pos.
func validateRework(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	if s.Type != StepAgent {
		errs.add(CodeInvalidValue, path, "rework is only valid on an agent step")
		return
	}
	if s.Wake != nil {
		errs.add(CodeConflict, path, "rework cannot be combined with wake")
	}
	r := *s.Rework
	stepPath := joinPath(path, "step")
	i, ok := first[r.Step]
	switch {
	case r.Step == "":
		errs.add(CodeRequired, stepPath, "rework needs the step to send back")
	case order.crosses(r.Step, first):
		errs.add(CodeInvalidValue, stepPath, crossesBranch, "rework", r.Step)
	case !ok:
		errs.add(CodeUnknownStep, stepPath, "unknown step %q", r.Step)
	case i >= pos:
		errs.add(CodeForwardRef, stepPath, "step %q is not declared before this step", r.Step)
	case w.Steps[i].Type != StepAgent:
		errs.add(CodeInvalidValue, stepPath, "rework must name an agent step")
	case !order.sure(r.Step, s.ID):
		errs.add(CodeInvalidValue, stepPath, "step %q does not always run before this step", r.Step)
	case actsBetween(w, i, pos) != "":
		errs.add(CodeInvalidValue, stepPath, goesBackOverAction, r.Step, actsBetween(w, i, pos))
	}
	if r.MaxRounds != nil && (*r.MaxRounds < 1 || *r.MaxRounds > workflows.MaxReworkRounds) {
		errs.add(CodeInvalidValue, joinPath(path, "max_rounds"), "max_rounds must be from 1 to %d", workflows.MaxReworkRounds)
	}
	whenPath := joinPath(path, "when")
	if r.When == nil {
		errs.add(CodeRequired, whenPath, "rework needs when.field and when.equals")
		return
	}
	fieldPath := joinPath(whenPath, "field")
	var field *OutputField
	if s.Output != nil {
		if j := slices.IndexFunc(s.Output.Fields, func(f OutputField) bool { return f.Name == r.When.Field }); j >= 0 {
			field = &s.Output.Fields[j]
		}
	}
	switch {
	case r.When.Field == "":
		errs.add(CodeRequired, fieldPath, "rework needs the output field to test")
	case field == nil:
		errs.add(CodeInvalidValue, fieldPath, "field %q is not declared in this step's output", r.When.Field)
	case field.Type != InputString || len(field.Enum) == 0:
		errs.add(CodeInvalidValue, fieldPath, "field %q must be a string output field with an enum", r.When.Field)
	case !slices.Contains(field.Enum, r.When.Equals):
		errs.add(CodeInvalidValue, joinPath(whenPath, "equals"), "%q is not a value of field %q", r.When.Equals, r.When.Field)
	}
}

// domain maps a normalized rework block.
func (r StepRework) domain() *workflows.Rework {
	rework := &workflows.Rework{Step: r.Step, MaxRounds: *r.MaxRounds}
	if r.When != nil {
		rework.Field, rework.Equals = r.When.Field, r.When.Equals
	}
	return rework
}
