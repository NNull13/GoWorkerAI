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
