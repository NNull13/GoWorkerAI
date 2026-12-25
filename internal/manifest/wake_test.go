package manifest

import (
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func wakeOutput() *Output {
	return &Output{Fields: []OutputField{
		{Name: "next", Type: InputString, Required: true, MaxBytes: 8, Enum: []string{"wait", "done"}},
		{Name: "notes", Type: InputString, MaxBytes: 8000},
	}}
}

func TestValidateWake(t *testing.T) {
	for _, tt := range []struct {
		name, field, code, message string
		edit                       func(*Step)
	}{
		{"valid", "", "", "", func(*Step) {}},
		{"no output", "steps[0].wake.output", CodeInvalidValue, "next", func(s *Step) { s.Output = nil }},
		{"next without done", "steps[0].wake.output", CodeInvalidValue, "next", func(s *Step) {
			s.Output.Fields[0].Enum = []string{"wait", "later"}
		}},
		{"optional next", "steps[0].wake.output", CodeInvalidValue, "next", func(s *Step) { s.Output.Fields[0].Required = false }},
		{"zero wakes", "steps[0].wake.max_wakes", CodeInvalidValue, "from 1 to 50", func(s *Step) { s.Wake.MaxWakes = new(0) }},
		{"too many wakes", "steps[0].wake.max_wakes", CodeInvalidValue, "from 1 to 50", func(s *Step) { s.Wake.MaxWakes = new(51) }},
		{"unknown kind", "steps[0].wake.on[1]", CodeInvalidValue, "unknown mailbox kind", func(s *Step) {
			s.Wake.On = []string{"child_failed", "child_bored"}
		}},
		{"repeated kind", "steps[0].wake.on[1]", CodeInvalidValue, "more than once", func(s *Step) {
			s.Wake.On = []string{"child_failed", "child_failed"}
		}},
		{"bad batch", "steps[0].wake.batch", CodeInvalidDuration, "invalid duration", func(s *Step) { s.Wake.Batch = "soon" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			editWorkflow(&c, func(w *Workflow) {
				w.Steps[0].Output = wakeOutput()
				w.Steps[0].Wake = &StepWake{}
				tt.edit(&w.Steps[0])
			})
			err := c.Validate(testAdapters)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireManifestProblem(t, err, "workflows.fix."+tt.field, tt.code, tt.message)
		})
	}
	c := validConfig()
	editWorkflow(&c, func(w *Workflow) { w.Steps[1].Wake = &StepWake{} })
	requireManifestProblem(t, c.Validate(testAdapters), "workflows.fix.steps[1].wake", CodeInvalidValue, "only valid on an agent step")
}

func TestWakeDefaultsReachTheCatalogAndAuthority(t *testing.T) {
	c := validConfig()
	editWorkflow(&c, func(w *Workflow) {
		w.Steps[0].Output = wakeOutput()
		w.Steps[0].Wake = &StepWake{}
	})
	cat, err := c.normalized().Catalog()
	if err != nil {
		t.Fatal(err)
	}
	wake := cat.Workflows["fix"].Steps[0].Wake
	if wake == nil || wake.Batch != 2*time.Minute || wake.MaxWakes != 12 ||
		!slices.Equal(wake.On, workflows.DefaultWakeOn) {
		t.Fatalf("wake = %+v", wake)
	}
	before, _ := authority.Of(cat, "backend", "fix")
	editWorkflow(&c, func(w *Workflow) { w.Steps[0].Wake = &StepWake{MaxWakes: new(13), Batch: "30s"} })
	cat, err = c.normalized().Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if wake := cat.Workflows["fix"].Steps[0].Wake; wake.MaxWakes != 13 || wake.Batch != 30*time.Second {
		t.Fatalf("wake = %+v", wake)
	}
	if after, _ := authority.Of(cat, "backend", "fix"); after == before {
		t.Fatal("a wake budget change must change workflow authority")
	}
}
