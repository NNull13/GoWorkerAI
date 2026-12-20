//go:build unix

package main

import (
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/internal/config"
)

func TestRegistryNames(t *testing.T) {
	if got := newRegistry().Names(); !slices.Equal(got, []string{"claude", "codex", "command", "fake"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestRegistryBuildsAgents(t *testing.T) {
	r := newRegistry()
	for name, opts := range map[string]agents.Options{
		agents.Fake:    {},
		agents.Command: {Argv: []string{"echo"}},
		agents.Codex:   {Executable: "/opt/codex"},
		claude.Name:    {Executable: "/opt/claude"},
	} {
		if a, err := r.New(name, opts); err != nil || a == nil {
			t.Errorf("New(%q) = %v, %v", name, a, err)
		}
	}
	rejected := map[string]agents.Options{
		"shell":        {},
		agents.Command: {},
	}
	for name, opts := range rejected {
		if _, err := r.New(name, opts); err == nil {
			t.Errorf("New(%q) accepted", name)
		}
	}
	if _, err := r.New(agents.Command, agents.Options{Argv: []string{"echo"}, Executable: "/opt/x"}); err == nil {
		t.Error("command accepted an executable")
	}
	if _, err := r.New(agents.Codex, agents.Options{Argv: []string{"echo"}}); err == nil {
		t.Error("codex accepted argv")
	}
	if _, err := r.New(agents.Codex, agents.Options{Executable: "relative"}); err == nil {
		t.Error("codex accepted a relative executable")
	}
	if _, err := r.New(claude.Name, agents.Options{Argv: []string{"echo"}}); err == nil {
		t.Error("claude accepted argv")
	}
	if _, err := r.New(claude.Name, agents.Options{Executable: "relative"}); err == nil {
		t.Error("claude accepted a relative executable")
	}
}

func TestManifestAdaptersExcludeInternalAgents(t *testing.T) {
	var names []string
	for _, a := range manifestAdapters() {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{agents.Fake, agents.Codex, claude.Name}) {
		t.Fatalf("manifest adapters = %v, want fake, codex and claude (command stays internal)", names)
	}
	adapters := manifestAdapters()
	if !adapters[1].AcceptsExecutable || len(adapters[1].Shells) != 2 || adapters[1].DefaultShell == "" {
		t.Fatalf("codex adapter lost its spec: %+v", adapters[1])
	}
	for name, wantVersion := range map[string]bool{agents.Fake: false, agents.Command: false, agents.Codex: true, claude.Name: true} {
		e, ok := newRegistry().Lookup(name)
		if !ok || (e.Version != nil) != wantVersion {
			t.Errorf("Lookup(%q): ok=%v, has Version=%v, want %v", name, ok, e.Version != nil, wantVersion)
		}
	}
}

func claudeManifest(t *testing.T, profile config.Profile) error {
	t.Helper()
	_, err := (config.Config{
		APIVersion: config.APIVersion,
		Projects:   map[string]config.Project{"repo": {Root: t.TempDir()}},
		Profiles:   map[string]config.Profile{"reviewer": profile},
		Workflows: map[string]config.Workflow{"review": {
			Projects: []string{"repo"},
			Steps:    []config.Step{{ID: "review", Type: config.StepAgent, Profile: "reviewer"}},
		}},
	}).Canonical(manifestAdapters())
	return err
}

func TestManifestsAcceptClaudeReadOnlyOnly(t *testing.T) {
	for _, shell := range []string{"", config.ShellReadOnly} {
		profile := config.Profile{Adapter: claude.Name, Native: config.Native{Shell: shell}}
		if err := claudeManifest(t, profile); err != nil {
			t.Errorf("shell %q rejected: %v", shell, err)
		}
	}
	for _, shell := range []string{config.ShellWorkspace, config.ShellNone} {
		profile := config.Profile{Adapter: claude.Name, Native: config.Native{Shell: shell}}
		if err := claudeManifest(t, profile); err == nil {
			t.Errorf("shell %q accepted for claude", shell)
		}
	}
}
