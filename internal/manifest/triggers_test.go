package manifest

import "testing"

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
