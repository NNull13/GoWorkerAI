package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestInitCoordinatorTemplate(t *testing.T) {
	// The template fits the agent CLIs of the machine: give it both.
	bin := t.TempDir()
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := gitRepo(t, "go.mod")
	initOut, initErr := cliSuccess(t, "init", "--dir", root, "--template", "coordinator")
	if want := "warning: the repository has no commits, and a task starts from one; commit something first\n"; initErr != want {
		t.Fatalf("init stderr = %q, want %q", initErr, want)
	}
	generated := decodeCLIJSON[struct {
		Manifest  string   `json:"manifest"`
		Project   string   `json:"project"`
		Workflows []string `json:"workflows"`
	}](t, initOut)
	wantWorkflows := []string{"implement", "frontend", "simple", "design", "review", "coordinate"}
	if generated.Manifest != filepath.Join(root, "goworker.yaml") || !slices.Equal(generated.Workflows, wantWorkflows) {
		t.Fatalf("init output = %+v, want workflows %v", generated, wantWorkflows)
	}
	stdout, _ := cliSuccess(t, "config", "validate", generated.Manifest)
	if !decodeCLIJSON[struct{ Valid bool }](t, stdout).Valid {
		t.Fatalf("config validate output = %s", stdout)
	}
	catalog, err := manifest.Load(generated.Manifest, manifestAdapters())
	if err != nil {
		t.Fatal(err)
	}
	if got := catalog.Projects[generated.Project]; got.Root != root || !slices.Equal(got.Check.Argv, []string{"go", "test", "./..."}) {
		t.Errorf("generated project = %+v", got)
	}

	members := []struct{ name, role, adapter, access string }{
		{"coordinator", "Coordinator", "claude", workflows.AccessReadOnly},
		{"designer", "Designer", "claude", workflows.AccessReadOnly},
		{"implementer-codex", "Implementer", "codex", workflows.AccessEditAndRun},
		{"implementer-claude", "Implementer", "claude", workflows.AccessEdit},
		{"frontend", "Frontend", "claude", workflows.AccessEdit},
		{"reviewer-codex", "Reviewer", "codex", workflows.AccessReadOnly},
		{"reviewer-claude", "Reviewer", "claude", workflows.AccessReadOnly},
		{"helper", "Helper", "claude", workflows.AccessEdit},
	}
	if len(catalog.Team) != len(members) || len(catalog.Profiles) != len(members) {
		t.Fatalf("got %d team members and %d profiles, want %d of each", len(catalog.Team), len(catalog.Profiles), len(members))
	}
	for _, want := range members {
		member := catalog.Team[want.name]
		profile := catalog.Profiles[member.Profile]
		if member.Role != want.role || member.Profile != want.name || profile.Adapter != want.adapter || profile.Access != want.access {
			t.Errorf("%s: member = %+v, profile = %+v", want.name, member, profile)
		}
		if _, granted := catalog.SubmitGrant(member.Profile); granted != (want.name == "coordinator") {
			t.Errorf("%s: child submission granted = %t", want.name, granted)
		}
	}
	grant, ok := catalog.SubmitGrant("coordinator")
	if !ok || grant.ChildLimit() != 5 || !slices.Equal(grant.Workflows, []string{"implement", "frontend"}) {
		t.Errorf("coordinator grant = %+v", grant)
	}

	if len(catalog.Workflows) != len(wantWorkflows) {
		t.Fatalf("got %d workflows, want %d", len(catalog.Workflows), len(wantWorkflows))
	}
	for name, want := range map[string][]string{
		"implement":  {"Implementer", "check", "Reviewer", "approval"},
		"frontend":   {"Frontend", "Reviewer", "approval"},
		"simple":     {"Helper", "check"},
		"design":     {"Designer"},
		"review":     {"Reviewer"},
		"coordinate": {"Coordinator"},
	} {
		workflow := catalog.Workflows[name]
		var got []string
		for _, step := range workflow.Steps {
			if step.Kind == workflows.StepAgent {
				got = append(got, step.Role)
			} else {
				got = append(got, string(step.Kind))
			}
		}
		if !slices.Equal(got, want) || !slices.Equal(workflow.Projects, []string{generated.Project}) {
			t.Errorf("%s: steps = %v, want %v in project %q", name, got, want, generated.Project)
		}
	}
	implement := catalog.Workflows["implement"]
	reviewer, _, _ := implement.Step("review")
	approval, _, _ := implement.Step("approve")
	if !reviewer.CrossProvider || approval.Revise != "implement" {
		t.Errorf("implement review cross_provider = %t, approval revise = %q", reviewer.CrossProvider, approval.Revise)
	}

	// Like the desktop starter team, a reviewer sends work back and its
	// verdict judges the approval.
	for name, author := range map[string]string{"implement": "implement", "frontend": "frontend"} {
		workflow := catalog.Workflows[name]
		review, _, _ := workflow.Step("review")
		approve, _, _ := workflow.Step("approve")
		if review.Rework == nil || review.Rework.Step != author || review.Rework.Field != workflows.FieldVerdict {
			t.Errorf("%s: review rework = %+v, want verdict back to %s", name, review.Rework, author)
		}
		if approve.Judge != "review" || approve.Revise != author {
			t.Errorf("%s: approval judge = %q, revise = %q", name, approve.Judge, approve.Revise)
		}
	}
	// The coordinator waits for its children in turns instead of ending
	// once it has launched them.
	coordinate, _, _ := catalog.Workflows["coordinate"].Step("coordinate")
	if coordinate.Wake == nil || !coordinate.Wake.Wakes(workflows.MailboxChildFinished) || !coordinate.Wake.Wakes(workflows.MailboxChildFailed) {
		t.Errorf("coordinate wake = %+v", coordinate.Wake)
	}
}

func TestInitBasicTemplateAndInvalidSelection(t *testing.T) {
	root := gitRepo(t)
	path := filepath.Join(root, "goworker.yaml")
	readManifest := func() []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	defaultOutput, _ := cliSuccess(t, "init", "--dir", root)
	defaultManifest := readManifest()
	basicOutput, _ := cliSuccess(t, "init", "--dir", root, "--force", "--template", "basic")
	if defaultOutput != basicOutput || !bytes.Equal(defaultManifest, readManifest()) {
		t.Fatal("explicit basic template differs from the default")
	}
	requireCLIFailure(t, 2, `unknown init template "missing"`, "init", "--dir", root, "--force", "--template", "missing")
	if !bytes.Equal(defaultManifest, readManifest()) {
		t.Fatal("unknown template overwrote the manifest")
	}
}

// TestInitStarterTemplate checks that the team fits the agent CLIs of the
// machine: with two, nobody reviews the work of its own provider.
func TestInitStarterTemplate(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, implementer, reviewer string
		installed                   []string
	}{
		{"both", "claude", "codex", []string{"claude", "codex"}},
		{"only claude", "claude", "claude", []string{"claude"}},
		{"only codex", "codex", "codex", []string{"codex"}},
		{"none", "claude", "claude", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Git alone: its folder may hold real agent CLIs.
			bin := t.TempDir()
			if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
				t.Fatal(err)
			}
			for _, name := range tt.installed {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			root := gitRepo(t, "go.mod")
			t.Setenv("PATH", bin)
			_, stderr := cliSuccess(t, "init", "--dir", root, "--template", "starter")
			if warned := strings.Contains(stderr, "no agent CLI"); warned != (tt.installed == nil) {
				t.Errorf("init stderr = %q", stderr)
			}
			path := filepath.Join(root, "goworker.yaml")
			if stdout, stderr := cliSuccess(t, "config", "validate", path); strings.Contains(stdout+stderr, "warning") {
				t.Errorf("config validate = %s%s", stdout, stderr)
			}
			catalog, err := manifest.Load(path, manifestAdapters())
			if err != nil {
				t.Fatal(err)
			}
			got := []string{catalog.Profiles["implementer"].Adapter, catalog.Profiles["reviewer"].Adapter, catalog.Profiles["coordinator"].Adapter}
			if want := []string{tt.implementer, tt.reviewer, tt.reviewer}; !slices.Equal(got, want) {
				t.Errorf("implementer, reviewer and coordinator run on %v, want %v", got, want)
			}
		})
	}
}
