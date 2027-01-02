package workflows

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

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

func TestValidateAnswerCountsTheStoredSize(t *testing.T) {
	t.Parallel()
	out := Output{MaxBytes: 65536, Fields: []Input{{Name: "tasks", Type: InputList, Required: true, MaxItems: 50, Fields: []Input{{Name: "task", Type: InputString, Required: true, MaxBytes: 65536}}}}}
	list := func(items int, text string) json.RawMessage {
		data, err := json.Marshal(map[string]any{"tasks": slices.Repeat([]map[string]string{{"task": text}}, items)})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, tt := range []struct {
		name    string
		answer  json.RawMessage
		problem string
	}{
		{"small", list(2, "one"), ""},
		{"near the limit", list(1, strings.Repeat("x", 64400)), ""},
		{"quotes and line breaks", list(50, strings.Repeat("\"\n", 280)), "answer: takes 98815 bytes once stored"},
		{"over the declared limit", list(1, strings.Repeat("x", 65536)), "payload exceeds 65536 bytes"},
		{"wrong field", json.RawMessage(`{"other":1}`), "not declared"},
	} {
		got, err := out.ValidateAnswer("answer", tt.answer)
		if tt.problem != "" {
			if err == nil || !strings.Contains(err.Error(), tt.problem) || got != nil {
				t.Errorf("%s: %d bytes, %v, want %q", tt.name, len(got), err, tt.problem)
			}
			continue
		}
		if err != nil || string(got) != string(tt.answer) {
			t.Errorf("%s: %d bytes, %v", tt.name, len(got), err)
		}
	}
}

func TestResultStep(t *testing.T) {
	t.Parallel()
	agent := func(id string) Step { return Step{ID: id, Kind: StepAgent} }
	review := agent("review")
	review.Rework = &Rework{}
	approval := Step{ID: "ok", Kind: StepApproval, Judge: "judge"}
	for _, tt := range []struct {
		name   string
		steps  []Step
		ran    []string
		want   string
		wantOK bool
	}{
		{"the last that works", []Step{agent("plan"), agent("write"), {ID: "test", Kind: StepCheck}}, []string{"plan", "write", "test"}, "write", true},
		{"one that did not run", []Step{agent("plan"), agent("write")}, []string{"plan"}, "plan", true},
		{"not who judges", []Step{agent("write"), review, agent("judge"), approval}, []string{"write", "review", "judge", "ok"}, "write", true},
		{"a judge alone", []Step{review}, []string{"review"}, "review", true},
		{"nothing ran", []Step{agent("write")}, nil, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := Workflow{Steps: tt.steps}.ResultStep(func(step Step) bool { return slices.Contains(tt.ran, step.ID) })
			if got.ID != tt.want || ok != tt.wantOK {
				t.Errorf("ResultStep() = %q, %t, want %q, %t", got.ID, ok, tt.want, tt.wantOK)
			}
		})
	}
}
