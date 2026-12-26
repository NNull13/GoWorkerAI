package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// The simulated agent never edits files, so every starter step that uses it
// must opt out of the no-changes failure to reach its check or approval.
func TestStarterManifestsAllowTheSimulatedAgentToStayEmpty(t *testing.T) {
	adapters := manifest.Adapters{{Name: agents.Fake}}
	generated, err := renderManifest(initTemplates["basic"].manifest, t.TempDir(), starterTeam{})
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

// The coordinator starter must work on the machine that generates it: its
// team uses only installed CLIs and its limits fit the team, so it loads with
// neither errors nor warnings.
func TestCoordinatorStarterFitsInstalledCLIs(t *testing.T) {
	adapters := manifest.Adapters{
		{Name: claude.Name, Policies: claude.Policies(), ValidModel: claude.ValidModel},
		{Name: agents.Codex, Policies: codex.Policies(), ValidModel: codex.ValidModel},
	}
	for _, tt := range []struct {
		name          string
		claude, codex bool
		wantAdapters  []string
		wantMembers   []string
		wantCross     bool
	}{
		{"both", true, true, []string{"claude", "codex"}, []string{"implementer-codex", "implementer-claude", "reviewer-codex", "reviewer-claude"}, true},
		{"only claude", true, false, []string{"claude"}, []string{"implementer", "reviewer"}, false},
		{"only codex", false, true, []string{"codex"}, []string{"implementer", "reviewer"}, false},
		{"none", false, false, []string{"claude"}, []string{"implementer", "reviewer"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := renderManifest(initTemplates["coordinator"].manifest, t.TempDir(), newStarterTeam(tt.claude, tt.codex))
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
			payload, err := manifest.LoadSnapshot(file, adapters)
			if err != nil {
				t.Fatalf("%v\n%s", err, data)
			}
			catalog, err := manifest.Parse(payload, adapters)
			if err != nil {
				t.Fatal(err)
			}
			if warnings := manifest.Warnings(catalog); len(warnings) > 0 {
				t.Errorf("warnings: %q", warnings)
			}
			var used []string
			for _, profile := range catalog.Profiles {
				if !slices.Contains(used, profile.Adapter) {
					used = append(used, profile.Adapter)
				}
			}
			slices.Sort(used)
			if !slices.Equal(used, tt.wantAdapters) {
				t.Errorf("adapters = %v, want %v", used, tt.wantAdapters)
			}
			for _, member := range tt.wantMembers {
				if _, ok := catalog.Team[member]; !ok {
					t.Errorf("team lacks %s", member)
				}
			}
			if got := strings.Contains(string(data), "cross_provider: true"); got != tt.wantCross {
				t.Errorf("cross_provider true = %v, want %v", got, tt.wantCross)
			}
		})
	}
}

func TestStarterSplitTaskHasNoLaunchGrant(t *testing.T) {
	t.Parallel()
	adapters := manifest.Adapters{{Name: agents.Codex, Policies: codex.Policies()}}
	dir := t.TempDir()
	raw, err := renderManifest(initTemplates["starter"].manifest, dir, starterTeam{Adapter: agents.Codex, Parallel: 3})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "goworker.yaml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := manifest.LoadSnapshot(path, adapters)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := manifest.Parse(snapshot, adapters)
	if err != nil {
		t.Fatal(err)
	}
	if warnings := manifest.Warnings(catalog); len(warnings) > 0 {
		t.Errorf("warnings = %q", warnings)
	}
	flow := catalog.Workflows["split-task"]
	if len(flow.Steps) != 2 || flow.Steps[1].Send == nil || flow.Steps[1].Send.Workflow != "implement" {
		t.Fatalf("split workflow = %+v", flow)
	}
	candidates := catalog.StepProfiles(flow.Steps[0])
	if len(candidates) != 1 || catalog.Profiles[candidates[0]].Access != workflows.AccessReadOnly {
		t.Fatalf("split profiles = %v", candidates)
	}
	if _, ok := catalog.SubmitGrant(candidates[0]); ok {
		t.Fatal("split profile can submit work directly")
	}
}
