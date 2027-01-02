package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func sendConfig(root string) configDTO {
	text := Input{Type: InputString, Required: true, MaxBytes: 8}
	return configDTO{
		APIVersion: APIVersion, Projects: map[string]Project{"repo": {Root: root}, "api": {Root: root}},
		Profiles: map[string]Profile{"reader": {Adapter: "fake"}},
		Workflows: map[string]Workflow{
			"parent": {Projects: []string{"repo"}, Steps: []Step{
				{ID: "split", Type: StepAgent, Profile: "reader", Output: &Output{Fields: []OutputField{{Name: "tasks", Type: "list", Required: true, MaxItems: 2, Fields: []OutputField{{Name: "task", Type: InputString, Required: true, MaxBytes: 8}}}}}},
				{ID: "send", Type: StepWorkflow, Workflow: "child", ForEach: "split.tasks", With: map[string]StepValue{"task": {From: "item.task"}}},
			}},
			"child": {Projects: []string{"repo"}, Inputs: map[string]Input{"task": text}, Steps: []Step{{ID: "agent", Type: StepAgent, Profile: "reader"}}},
		},
	}
}

func TestValidateWorkflowSend(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, tt := range []struct {
		name    string
		change  func(*configDTO)
		problem string
	}{
		{"valid", func(*configDTO) {}, ""},
		{"unknown", func(c *configDTO) { c.Workflows["parent"].Steps[1].Workflow = "missing" }, "unknown workflow"},
		{"project mismatch", func(c *configDTO) { c.Workflows["parent"].Steps[1].Project = "api" }, "does not run on project"},
		{"bad list", func(c *configDTO) { c.Workflows["parent"].Steps[0].Output.Fields[0].MaxItems = 51 }, "max_items must"},
		{"forward list", func(c *configDTO) { steps := c.Workflows["parent"].Steps; steps[0], steps[1] = steps[1], steps[0] }, "earlier agent step"},
		{"source is list", func(c *configDTO) { c.Workflows["parent"].Steps[1].With["task"] = StepValue{From: "split.tasks"} }, "is a list"},
		{"unknown item field", func(c *configDTO) { c.Workflows["parent"].Steps[1].With["task"] = StepValue{From: "item.other"} }, "has no field"},
		{"wrong kind", func(c *configDTO) {
			c.Workflows["parent"].Steps[0].Output.Fields[0].Fields[0] = OutputField{Name: "task", Type: InputBoolean}
		}, "takes string, and item.task is boolean"},
		{"optional item field", func(c *configDTO) {
			c.Workflows["parent"].Steps[0].Output.Fields[0].Fields[0].Required = false
		}, "item.task is optional"},
		{"optional input of the task", func(c *configDTO) {
			optionalInput(c)
			c.Workflows["parent"].Steps[1].With["task"] = StepValue{From: "input.task"}
		}, "input.task is optional"},
		{"optional input that is inherited", func(c *configDTO) {
			optionalInput(c)
			delete(c.Workflows["parent"].Steps[1].With, "task")
		}, "input.task is optional"},
		{"optional field of a step", func(c *configDTO) {
			split := c.Workflows["parent"].Steps[0].Output
			split.Fields = append(split.Fields, OutputField{Name: "note", Type: InputString, MaxBytes: 8})
			c.Workflows["parent"].Steps[1].With["task"] = StepValue{From: "split.note"}
		}, "split.note is optional"},
		{"optional into optional", func(c *configDTO) {
			c.Workflows["parent"].Steps[0].Output.Fields[0].Fields[0].Required = false
			c.Workflows["child"].Inputs["task"] = Input{Type: InputString, MaxBytes: 8}
		}, ""},
		{"result of another send", func(c *configDTO) {
			w := c.Workflows["parent"]
			w.Steps = append(w.Steps, Step{ID: "one", Type: StepWorkflow, Workflow: "child", With: map[string]StepValue{"task": {Value: json.RawMessage(`"x"`)}}},
				Step{ID: "two", Type: StepWorkflow, Workflow: "child", With: map[string]StepValue{"task": {From: "one.result"}}})
			c.Workflows["parent"] = w
		}, ""},
		{"literal", func(c *configDTO) {
			c.Workflows["parent"].Steps[1].With["task"] = StepValue{Value: json.RawMessage(`"ok"`)}
		}, ""},
		{"async failure", func(c *configDTO) { s := &c.Workflows["parent"].Steps[1]; s.Wait = new(false); s.OnFailure = "stop" }, "on_failure requires waiting"},
		{"decision reads scalar", func(c *configDTO) {
			w := c.Workflows["parent"]
			w.Steps = append(w.Steps, Step{ID: "choose", Type: StepDecision, Paths: []StepPath{{Name: "worked", Rules: []rules.Rule{{Field: "send.ok", Is: "equals", Value: "true"}}}}})
			c.Workflows["parent"] = w
		}, ""},
		{"decision cannot read list", func(c *configDTO) {
			w := c.Workflows["parent"]
			w.Steps = append(w.Steps, Step{ID: "choose", Type: StepDecision, Paths: []StepPath{{Name: "worked", Rules: []rules.Rule{{Field: "send.tasks", Is: "equals", Value: "true"}}}}})
			c.Workflows["parent"] = w
		}, "a decision cannot read a list"},
		{"a step that asks", func(c *configDTO) { c.Workflows["parent"].Steps[0].Asks = true }, ""},
		{"a send that asks", func(c *configDTO) { c.Workflows["parent"].Steps[1].Asks = true }, "steps[1].asks"},
		{"descriptions", func(c *configDTO) {
			describe(c, strings.Repeat("ñ", MaxWorkflowDescriptionChars), strings.Repeat("ñ", MaxInputDescriptionChars))
		}, ""},
		{"long workflow description", func(c *configDTO) { describe(c, strings.Repeat("x", MaxWorkflowDescriptionChars+1), "") }, "workflows.child.description"},
		{"long input description", func(c *configDTO) { describe(c, "", strings.Repeat("x", MaxInputDescriptionChars+1)) }, "workflows.child.inputs.task.description"},
		{"description with controls", func(c *configDTO) { describe(c, "a\x1b[2J", "") }, "workflows.child.description"},
		{"cycle", func(c *configDTO) {
			w := c.Workflows["child"]
			w.Steps = append(w.Steps, Step{ID: "back", Type: StepWorkflow, Workflow: "parent"})
			c.Workflows["child"] = w
		}, "child -> parent -> child"},
		{"cycle through grant", func(c *configDTO) {
			c.Tools = []Tool{{Name: workflows.TaskSubmitTool, Kind: "hub", Workflows: []string{"parent"}}}
			c.Profiles["launcher"] = Profile{Adapter: "fake", Tools: []string{workflows.TaskSubmitTool}}
			c.Workflows["child"].Steps[0].Profile = "launcher"
		}, "child -> parent -> child"},
		{"grant target cannot send", func(c *configDTO) {
			c.Tools = []Tool{{Name: workflows.TaskSubmitTool, Kind: "hub", Workflows: []string{"parent"}}}
		}, "in a task.submit grant and cannot send"},
		{"four sends", func(c *configDTO) {
			c.Workflows["child"] = Workflow{Projects: []string{"repo"}, Inputs: map[string]Input{"task": {Type: InputString, Required: true, MaxBytes: 8}}, Steps: []Step{{ID: "next", Type: StepWorkflow, Workflow: "two"}}}
			for _, route := range [][2]string{{"two", "three"}, {"three", "four"}} {
				c.Workflows[route[0]] = Workflow{Projects: []string{"repo"}, Steps: []Step{{ID: "next", Type: StepWorkflow, Workflow: route[1]}}}
			}
			c.Workflows["four"] = Workflow{Projects: []string{"repo"}, Steps: []Step{{ID: "read", Type: StepAgent, Profile: "reader"}}}
		}, "more than 3 levels"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := sendConfig(root)
			tt.change(&cfg)
			raw, err := cfg.Canonical(testAdapters)
			if tt.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tt.problem) {
					t.Fatalf("publication error = %v, want %q", err, tt.problem)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(raw, testAdapters); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func describe(c *configDTO, workflow, input string) {
	w := c.Workflows["child"]
	w.Description = workflow
	task := w.Inputs["task"]
	task.Description = input
	w.Inputs["task"] = task
	c.Workflows["child"] = w
}

func optionalInput(c *configDTO) {
	w := c.Workflows["parent"]
	w.Inputs = map[string]Input{"task": {Type: InputString, MaxBytes: 8}}
	c.Workflows["parent"] = w
}

func TestSendWarnings(t *testing.T) {
	t.Parallel()
	const start = "workflow parent step send: item.task "
	for _, tt := range []struct {
		name          string
		source, input Input
		want          string
	}{
		{"same", Input{MaxBytes: 8}, Input{MaxBytes: 8}, ""},
		{"smaller", Input{MaxBytes: 4}, Input{MaxBytes: 8}, ""},
		{"larger", Input{MaxBytes: 9}, Input{MaxBytes: 8}, "can have 9 bytes, more than the 8 of input task of workflow child"},
		{"same values", Input{MaxBytes: 9, Enum: []string{"a"}}, Input{MaxBytes: 8, Enum: []string{"a", "b"}}, ""},
		{"other values", Input{MaxBytes: 8, Enum: []string{"a", "b", "c"}}, Input{MaxBytes: 8, Enum: []string{"a"}}, `can be "b", "c", which is not accepted by input task of workflow child`},
		{"long value", Input{MaxBytes: 9, Enum: []string{"a", "123456789"}}, Input{MaxBytes: 8}, `can be "123456789", which is not accepted by input task of workflow child`},
		{"any value", Input{MaxBytes: 8}, Input{MaxBytes: 8, Enum: []string{"a"}}, "can be any value, and an enum limits input task of workflow child"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := sendConfig(t.TempDir())
			field := &cfg.Workflows["parent"].Steps[0].Output.Fields[0].Fields[0]
			field.MaxBytes, field.Enum = tt.source.MaxBytes, tt.source.Enum
			tt.input.Type, tt.input.Required = InputString, true
			cfg.Workflows["child"].Inputs["task"] = tt.input
			check := func(where string) {
				cat, err := Parse(mustCanonical(t, cfg), testAdapters)
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				if tt.want != "" {
					want = []string{where + tt.want}
				}
				if got := sendWarnings(cat); !slices.Equal(got, want) {
					t.Errorf("warnings = %q, want %q", got, want)
				}
			}
			check(start)
			// An input of the task that goes on follows the same rule.
			parent := cfg.Workflows["parent"]
			tt.source.Type, tt.source.Required = InputString, true
			parent.Inputs = map[string]Input{"task": tt.source}
			delete(parent.Steps[1].With, "task")
			cfg.Workflows["parent"] = parent
			check("workflow parent step send: input.task ")
		})
	}
}

func TestSplitTaskExamplePublishes(t *testing.T) {
	t.Parallel()
	raw, err := examples.Manifests.ReadFile("split-task.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "split-task.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "/absolute/path/to/project", string(root), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	step := cfg.Workflows["split-task"].Steps[1]
	if step.Send == nil || step.Send.ForEach != "split.tasks" || !step.Send.Waits() {
		t.Fatalf("example send = %+v", step.Send)
	}
}

func TestWorkflowWithoutProjects(t *testing.T) {
	t.Parallel()

	cfg := validConfig()
	cfg.Projects = nil
	editWorkflow(&cfg, func(w *Workflow) { w.Projects = nil })
	cat, err := cfg.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(testAdapters); err != nil {
		t.Fatal(err)
	}
	if cat.Workflows["fix"].AllowsProject("backend") {
		t.Fatal("projectless workflow can run on backend")
	}
	if warnings := Warnings(cat); len(warnings) != 0 {
		t.Fatalf("projectless warnings = %v", warnings)
	}

	cfg.Projects = map[string]Project{"backend": {Root: t.TempDir(), Check: Command{Argv: []string{"go", "test"}}}}
	requireManifestProblem(t, cfg.Validate(testAdapters), "workflows.fix.projects", CodeRequired, "")
	editWorkflow(&cfg, func(w *Workflow) { w.Projects = []string{"backend"} })
	if err := cfg.Validate(testAdapters); err != nil {
		t.Fatalf("attach project: %v", err)
	}
	attached, err := cfg.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if changes := authority.Changes(cat, attached); !slices.Contains(changes, "workflow/fix/backend") {
		t.Fatalf("attaching does not report workflow authority: %v", changes)
	}
}
