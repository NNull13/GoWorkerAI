package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// The simulated agent never edits files, so every starter step that uses it
// must opt out of the no-changes failure to reach its check or approval.
func TestStarterManifestsAllowTheSimulatedAgentToStayEmpty(t *testing.T) {
	adapters := manifest.Adapters{{Name: agents.Fake}}
	generated, err := renderManifest(initTemplates["basic"].manifest, t.TempDir(), "goworker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{"generated": filepath.Join(dir, "goworker.yaml")}
	if err := os.WriteFile(files["generated"], generated, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, examples.Manifests); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fix-issue", "write-tests", "review-only"} {
		files[name] = filepath.Join(dir, name+".yaml")
	}
	for name, file := range files {
		payload, err := manifest.LoadSnapshot(file, adapters)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		catalog, err := manifest.Parse(payload, adapters)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for id, workflow := range catalog.Workflows {
			for _, step := range workflow.Steps {
				if step.Kind == workflows.StepAgent && !step.AllowEmpty {
					t.Errorf("%s: workflow %s step %s lacks allow_empty", name, id, step.ID)
				}
			}
		}
	}
}
