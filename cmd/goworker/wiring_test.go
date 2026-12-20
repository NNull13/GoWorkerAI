//go:build unix

package main

import (
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
)

func TestRegistryNames(t *testing.T) {
	if got := newRegistry().Names(); !slices.Equal(got, []string{"codex", "command", "fake"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestRegistryBuildsAgents(t *testing.T) {
	r := newRegistry()
	for name, opts := range map[string]agents.Options{
		agents.Fake:    {},
		agents.Command: {Argv: []string{"echo"}},
		agents.Codex:   {Executable: "/opt/codex"},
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
}

func TestManifestAdaptersExcludeInternalAgents(t *testing.T) {
	var names []string
	for _, a := range manifestAdapters() {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{agents.Fake, agents.Codex}) {
		t.Fatalf("manifest adapters = %v, want fake and codex (command stays internal)", names)
	}
	adapters := manifestAdapters()
	if !adapters[1].AcceptsExecutable || len(adapters[1].Shells) != 2 || adapters[1].DefaultShell == "" {
		t.Fatalf("codex adapter lost its spec: %+v", adapters[1])
	}
	for name, wantVersion := range map[string]bool{agents.Fake: false, agents.Command: false, agents.Codex: true} {
		e, ok := newRegistry().Lookup(name)
		if !ok || (e.Version != nil) != wantVersion {
			t.Errorf("Lookup(%q): ok=%v, has Version=%v, want %v", name, ok, e.Version != nil, wantVersion)
		}
	}
}
