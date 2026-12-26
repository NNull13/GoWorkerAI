package manifest

import (
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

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
