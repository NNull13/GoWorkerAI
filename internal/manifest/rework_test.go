package manifest

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// reworkStep makes steps[2] of the fix workflow a review that sends implement
// back when its verdict is "changes".
func reworkStep(w *Workflow) {
	w.Steps[2].Output = &Output{Fields: []OutputField{
		{Name: "verdict", Type: InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}},
		{Name: "findings", Type: InputString, MaxBytes: 2000},
	}}
	w.Steps[2].Rework = &StepRework{Step: "implement", When: &ReworkWhen{Field: "verdict", Equals: "changes"}}
}

func reworkConfig() configDTO {
	c := validConfig()
	editProfile(&c, "dev", func(p *Profile) { p.Access = AccessEditAndRun })
	editWorkflow(&c, reworkStep)
	return c
}

func TestValidateRework(t *testing.T) {
	const at = "workflows.fix.steps[2].rework"
	for _, tt := range []struct {
		name, path, code, message string
		edit                      func(*configDTO, *Step)
	}{
		{"valid", "", "", "", func(*configDTO, *Step) {}},
		{"valid with rounds", "", "", "", func(_ *configDTO, s *Step) { s.Rework.MaxRounds = new(5) }},
		{"no step", at + ".step", CodeRequired, "step to send back", func(_ *configDTO, s *Step) { s.Rework.Step = "" }},
		{"unknown step", at + ".step", CodeUnknownStep, `unknown step "deploy"`, func(_ *configDTO, s *Step) { s.Rework.Step = "deploy" }},
		{"itself", at + ".step", CodeForwardRef, "not declared before", func(_ *configDTO, s *Step) { s.Rework.Step = "summarize" }},
		{"later step", at + ".step", CodeForwardRef, "not declared before", func(_ *configDTO, s *Step) { s.Rework.Step = "review" }},
		{"check step", at + ".step", CodeInvalidValue, "must name an agent step", func(_ *configDTO, s *Step) { s.Rework.Step = "test" }},
		{"read-only target", at + ".step", CodeInvalidValue, `access "read_only"`, func(c *configDTO, _ *Step) {
			editProfile(c, "dev", func(p *Profile) { p.Access = "" })
		}},
		{"zero rounds", at + ".max_rounds", CodeInvalidValue, "from 1 to 5", func(_ *configDTO, s *Step) { s.Rework.MaxRounds = new(0) }},
		{"too many rounds", at + ".max_rounds", CodeInvalidValue, "from 1 to 5", func(_ *configDTO, s *Step) { s.Rework.MaxRounds = new(6) }},
		{"no condition", at + ".when", CodeRequired, "when.field and when.equals", func(_ *configDTO, s *Step) { s.Rework.When = nil }},
		{"no field", at + ".when.field", CodeRequired, "output field", func(_ *configDTO, s *Step) { s.Rework.When.Field = "" }},
		{"undeclared field", at + ".when.field", CodeInvalidValue, "not declared", func(_ *configDTO, s *Step) { s.Rework.When.Field = "status" }},
		{"no output", at + ".when.field", CodeInvalidValue, "not declared", func(_ *configDTO, s *Step) { s.Output = nil }},
		{"field without enum", at + ".when.field", CodeInvalidValue, "string output field with an enum", func(_ *configDTO, s *Step) { s.Rework.When.Field = "findings" }},
		{"value outside the enum", at + ".when.equals", CodeInvalidValue, `"rejected" is not a value`, func(_ *configDTO, s *Step) { s.Rework.When.Equals = "rejected" }},
		{"with wake", at, CodeConflict, "wake", func(_ *configDTO, s *Step) {
			s.Output.Fields = append(s.Output.Fields, wakeOutput().Fields[0])
			s.Wake = &StepWake{}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := reworkConfig()
			editWorkflow(&c, func(w *Workflow) { tt.edit(&c, &w.Steps[2]) })
			err := c.Validate(testAdapters)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireManifestProblem(t, err, tt.path, tt.code, tt.message)
		})
	}
	c := reworkConfig()
	editWorkflow(&c, func(w *Workflow) { w.Steps[3].Rework = w.Steps[2].Rework })
	requireManifestProblem(t, c.Validate(testAdapters), "workflows.fix.steps[3].rework", CodeInvalidValue, "only valid on an agent step")
}

func TestReworkDecodesAndReachesTheCatalogAndAuthority(t *testing.T) {
	const step = `{"id":"review","type":"agent","profile":"reviewer","output":{"fields":[
		{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]}]},
		"rework":{"step":"implement","when":{"field":"verdict","equals":"changes"}%s}}`
	manifest := func(extra string) string {
		return `{"apiVersion":"goworker/v1","projects":{"app":{"root":"/work/app"}},
		"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake"}},
		"workflows":{"fix":{"projects":["app"],"steps":[{"id":"implement","type":"agent","profile":"dev"},` +
			strings.Replace(step, "%s", extra, 1) + `]}}}`
	}
	cat, err := Parse([]byte(manifest("")), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	want := workflows.Rework{Step: "implement", Field: "verdict", Equals: "changes", MaxRounds: workflows.DefaultReworkRounds}
	if got := cat.Workflows["fix"].Steps[1].Rework; got == nil || *got != want {
		t.Fatalf("rework = %+v, want %+v", got, want)
	}
	before, _ := workflows.Authority(cat, "app", "fix")
	cat, err = Parse([]byte(manifest(`,"max_rounds":3`)), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := workflows.Authority(cat, "app", "fix"); after == before {
		t.Fatal("a rework budget change must change workflow authority")
	}
	_, err = Parse([]byte(manifest(`,"rounds":3`)), testAdapters)
	requireManifestProblem(t, err, "workflows.fix.steps[1].rework.rounds", CodeUnknownField, "")
}
