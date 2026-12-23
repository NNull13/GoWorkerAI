package manifest

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestValidateApprovalPolicyAndJudge(t *testing.T) {
	const at = "workflows.fix.steps[3]"
	judged := func(w *Workflow) {
		w.Steps[2].Output = &Output{Fields: []OutputField{
			{Name: "verdict", Type: InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}},
			{Name: "needs_human", Type: InputBoolean},
			{Name: "risk_reasons", Type: InputString, MaxBytes: 500},
		}}
		w.Steps[3].Judge, w.Steps[3].Policy = "summarize", workflows.ApprovalByRisk
	}
	for _, tt := range []struct {
		name, path, code, message string
		edit                      func(*Workflow)
	}{
		{"valid", "", "", "", func(*Workflow) {}},
		{"unknown policy", at + ".policy", CodeInvalidValue, `unknown policy "sometimes"`, func(w *Workflow) { w.Steps[3].Policy = "sometimes" }},
		{"policy on an agent step", "workflows.fix.steps[2].policy", CodeInvalidValue, "only valid on an approval step", func(w *Workflow) { w.Steps[2].Policy = workflows.ApprovalNever }},
		{"judge on an agent step", "workflows.fix.steps[2].judge", CodeInvalidValue, "only valid on an approval step", func(w *Workflow) { w.Steps[2].Judge = "implement" }},
		{"unknown judge", at + ".judge", CodeUnknownStep, `unknown step "audit"`, func(w *Workflow) { w.Steps[3].Judge = "audit" }},
		{"check judge", at + ".judge", CodeInvalidValue, "agent step with an output", func(w *Workflow) { w.Steps[3].Judge = "test" }},
		{"judge without output", at + ".judge", CodeInvalidValue, "agent step with an output", func(w *Workflow) { w.Steps[2].Output = nil }},
		{"judge without verdict", at + ".judge", CodeInvalidValue, `declare a "verdict" string field`, func(w *Workflow) { w.Steps[2].Output.Fields = w.Steps[2].Output.Fields[1:] }},
		{"needs_human not boolean", at + ".judge", CodeInvalidValue, `"needs_human" must be a boolean`, func(w *Workflow) {
			w.Steps[2].Output.Fields[1] = OutputField{Name: "needs_human", Type: InputString, MaxBytes: 5}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			editWorkflow(&c, judged)
			editWorkflow(&c, tt.edit)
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
}

func TestJudgeReachesTheCatalogAndAuthority(t *testing.T) {
	manifest := func(gate string) string {
		return `{"apiVersion":"goworker/v1","projects":{"app":{"root":"/work/app"}},
		"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake"}},
		"workflows":{"fix":{"projects":["app"],"steps":[{"id":"implement","type":"agent","profile":"dev"},
		{"id":"review","type":"agent","profile":"reviewer","output":{"fields":[{"name":"verdict","type":"string","max_bytes":10}]}},
		{"id":"gate","type":"approval","of":["implement","review"]` + gate + `}]}}}`
	}
	authority := func(gate string) (string, workflows.Step) {
		t.Helper()
		cat, err := Parse([]byte(manifest(gate)), testAdapters)
		if err != nil {
			t.Fatal(err)
		}
		digest, _ := workflows.Authority(cat, "app", "fix")
		return digest, cat.Workflows["fix"].Steps[2]
	}
	plain, _ := authority("")
	judged, step := authority(`,"judge":"review","policy":"never"`)
	if step.Judge != "review" || step.Policy != workflows.ApprovalNever {
		t.Fatalf("gate = %+v", step)
	}
	if judged == plain {
		t.Fatal("a judge must change workflow authority")
	}
	if policy, _ := authority(`,"judge":"review","policy":"always"`); policy != judged {
		t.Fatal("the approval policy must stay out of workflow authority, like the rails")
	}
}
