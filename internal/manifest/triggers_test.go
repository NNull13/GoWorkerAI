package manifest

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestSendCycleThroughTriggers(t *testing.T) {
	t.Parallel()
	send := func(id, workflow, project string) Step {
		return Step{ID: id, Type: StepWorkflow, Workflow: workflow, Project: project}
	}
	reader := agentStep("read", "reader")
	trigger := func(after, target, project string) triggerDTO {
		return triggerDTO{Source: triggers.WorkflowSource, Project: project, After: after, Target: triggerTarget{Workflow: target}}
	}
	for _, tt := range []struct {
		name     string
		steps    map[string][]Step
		triggers map[string]triggerDTO
		route    string
	}{
		{"back to the sender", map[string][]Step{"a": {send("go", "b", "")}, "b": {reader}}, map[string]triggerDTO{"again": trigger("b", "a", "repo")},
			"a -> (step go) b -> (trigger again) a"},
		{"after the sender", map[string][]Step{"a": {send("go", "b", "")}, "b": {reader}}, map[string]triggerDTO{"again": trigger("a", "a", "repo")}, "own"},
		{"through more workflows", map[string][]Step{"a": {reader}, "b": {send("go", "c", "")}, "c": {reader}},
			map[string]triggerDTO{"one": trigger("a", "b", "repo"), "two": trigger("c", "a", "repo")}, "b -> (step go) c -> (trigger two) a -> (trigger one) b"},
		{"from a parallel branch", map[string][]Step{"a": {{ID: "join", Type: StepParallel, Branches: []ParallelBranch{
			{Name: "x", Steps: []Step{send("go", "b", "")}}, {Name: "y", Steps: []Step{agentStep("look", "reader")}}}}}, "b": {reader}},
			map[string]triggerDTO{"again": trigger("b", "a", "repo")}, "a -> (step go) b -> (trigger again) a"},
		{"sends and starts without a circle", map[string][]Step{"a": {send("go", "b", "")}, "b": {reader}, "c": {reader}}, map[string]triggerDTO{"next": trigger("b", "c", "repo")}, ""},
		{"trigger of another project", map[string][]Step{"a": {send("go", "b", "repo")}, "b": {reader}}, map[string]triggerDTO{"next": trigger("b", "a", "api")}, ""},
		{"through another project", map[string][]Step{"a": {send("go", "b", "api")}, "b": {reader}}, map[string]triggerDTO{"next": trigger("b", "a", "api")},
			"a -> (step go) b -> (trigger next) a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := sendConfig(t.TempDir())
			cfg.Triggers, cfg.Workflows = tt.triggers, make(map[string]Workflow)
			for id, steps := range tt.steps {
				cfg.Workflows[id] = Workflow{Projects: []string{"repo", "api"}, Steps: steps}
			}
			_, err := cfg.Canonical(testAdapters)
			switch {
			case tt.route == "" && err != nil:
				t.Fatal(err)
			case tt.route == "own":
				// Only the trigger closes this circle, so its own check refuses it.
				if err == nil || !strings.Contains(err.Error(), "through its triggers") || strings.Contains(err.Error(), "(step") {
					t.Fatalf("error = %v", err)
				}
			case tt.route != "" && (err == nil || !strings.Contains(err.Error(), tt.route)):
				t.Fatalf("error = %v, want the route %s", err, tt.route)
			}
		})
	}
}

func TestWebhooksValidate(t *testing.T) {
	t.Parallel()
	const tunnel = "https://name.example.com"
	for _, tt := range []struct {
		name     string
		webhooks Webhooks
		wantPath string
	}{
		{"computer", Webhooks{Reach: "computer"}, ""},
		{"network with a port", Webhooks{Reach: "network", Port: 9000}, ""},
		{"outside", Webhooks{Reach: "outside", PublicURL: tunnel}, ""},
		{"outside with a port", Webhooks{Reach: "outside", PublicURL: tunnel + ":8443/"}, ""},
		{"no reach", Webhooks{}, "webhooks.reach"},
		{"unknown reach", Webhooks{Reach: "everyone"}, "webhooks.reach"},
		{"a port of the system", Webhooks{Reach: "computer", Port: 443}, "webhooks.port"},
		{"no such port", Webhooks{Reach: "computer", Port: 65536}, "webhooks.port"},
		{"outside without address", Webhooks{Reach: "outside"}, "webhooks.public_url"},
		{"outside without encryption", Webhooks{Reach: "outside", PublicURL: "http://name.example.com"}, "webhooks.public_url"},
		{"an address with a path", Webhooks{Reach: "outside", PublicURL: tunnel + "/hooks"}, "webhooks.public_url"},
		{"an address with a user", Webhooks{Reach: "outside", PublicURL: "https://ana@name.example.com"}, "webhooks.public_url"},
		{"an address without a host", Webhooks{Reach: "outside", PublicURL: "https://"}, "webhooks.public_url"},
		{"an address for nobody", Webhooks{Reach: "network", PublicURL: tunnel}, "webhooks.public_url"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			c.Webhooks = &tt.webhooks
			err := c.Validate(testAdapters)
			if tt.wantPath != "" {
				requireCodeAt(t, err, CodeInvalidValue, tt.wantPath)
				return
			}
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestWebhooksCatalog(t *testing.T) {
	t.Parallel()
	c := validConfig()
	if data := mustCanonical(t, c); strings.Contains(string(data), "webhooks") {
		t.Fatalf("canonical form without webhooks contains them: %s", data)
	}
	c.Webhooks = &Webhooks{Reach: "outside", PublicURL: " https://name.example.com/ "}
	cat, _, err := ParseSnapshot(mustCanonical(t, c), testAdapters)
	if want := (workflows.Webhooks{Reach: "outside", Port: 8765, PublicURL: "https://name.example.com"}); err != nil || cat.Webhooks != want {
		t.Fatalf("Webhooks = %+v, %v, want %+v", cat.Webhooks, err, want)
	}
}

func TestProjectlessManifestRejectsTriggers(t *testing.T) {
	t.Parallel()

	cfg := validConfig()
	cfg.Projects = nil
	editWorkflow(&cfg, func(w *Workflow) { w.Projects = nil })
	trigger := triggerDTO{Project: "backend"}
	trigger.Target.Workflow = "fix"
	cfg.Triggers = map[string]triggerDTO{"nightly": trigger}
	requireManifestProblem(t, cfg.Validate(testAdapters), "triggers.nightly.target", CodeInvalidValue, "target workflow must be allowed on the trigger project")
}
