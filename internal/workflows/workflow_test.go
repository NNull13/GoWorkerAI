package workflows

import "testing"

func TestWorkflowLookups(t *testing.T) {
	w := Workflow{Projects: []string{"a"}, Steps: []Step{{ID: "x"}, {ID: "y", Kind: StepCheck}}}
	if s, i, ok := w.Step("y"); !ok || i != 1 || s.Kind != StepCheck {
		t.Errorf("Step(y) = %v, %d, %v", s, i, ok)
	}
	if _, i, ok := w.Step("z"); ok || i != -1 {
		t.Errorf("Step(z) found = %v, %d", ok, i)
	}
	if !w.AllowsProject("a") || w.AllowsProject("b") {
		t.Error("AllowsProject mismatch")
	}
}

func TestApprovalRevisions(t *testing.T) {
	if got := (Step{}).RevisionLimit(); got != DefaultMaxRevisions {
		t.Errorf("default RevisionLimit = %d, want %d", got, DefaultMaxRevisions)
	}
	if got := (Step{MaxRevisions: 4}).RevisionLimit(); got != 4 {
		t.Errorf("RevisionLimit = %d, want 4", got)
	}
	w := Workflow{Steps: []Step{
		{ID: "plan", Kind: StepAgent}, {ID: "build", Kind: StepAgent}, {ID: "test", Kind: StepCheck}, {ID: "review", Kind: StepApproval},
	}}
	if i, ok := w.RevisedStep(3, nil); !ok || i != 1 {
		t.Errorf("RevisedStep(3) = %d, %v, want 1", i, ok)
	}
	if _, ok := w.RevisedStep(0, nil); ok {
		t.Error("RevisedStep(0) found a step")
	}
	if _, ok := (Workflow{Steps: []Step{{ID: "c", Kind: StepCheck}, {ID: "a", Kind: StepApproval}}}).RevisedStep(1, nil); ok {
		t.Error("RevisedStep found an agent step in a workflow without one")
	}
}

func TestRevisedStepHonoursRevise(t *testing.T) {
	w := Workflow{Steps: []Step{
		{ID: "implement", Kind: StepAgent}, {ID: "test", Kind: StepCheck}, {ID: "audit", Kind: StepAgent},
		{ID: "gate", Kind: StepApproval, Revise: "implement"},
	}}
	if i, ok := w.RevisedStep(3, nil); !ok || i != 0 {
		t.Errorf("RevisedStep(3) = %d, %v, want 0", i, ok)
	}
	w.Steps[3].Revise = ""
	if i, ok := w.RevisedStep(3, nil); !ok || i != 2 {
		t.Errorf("RevisedStep(3) without revise = %d, %v, want 2", i, ok)
	}
	w.Steps[3].Revise = "test"
	if _, ok := w.RevisedStep(3, nil); ok {
		t.Error("RevisedStep named a check step")
	}
}
