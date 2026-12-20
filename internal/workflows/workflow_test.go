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
