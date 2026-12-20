//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/antigravity"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestRegistryNames(t *testing.T) {
	if got := newRegistry().Names(); !slices.Equal(got, []string{"antigravity", "claude", "codex", "command", "fake"}) {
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
	if !slices.Equal(names, []string{agents.Fake, agents.Codex, claude.Name, antigravity.Name}) {
		t.Fatalf("manifest adapters = %v, want fake, codex and claude (command stays internal)", names)
	}
	adapters := manifestAdapters()
	if !adapters[1].AcceptsExecutable || len(adapters[1].Policies) != 3 {
		t.Fatalf("codex adapter lost its spec: %+v", adapters[1])
	}
	for name, wantVersion := range map[string]bool{agents.Fake: false, agents.Command: false, agents.Codex: true, claude.Name: true} {
		e, ok := newRegistry().Lookup(name)
		if !ok || (e.Version != nil) != wantVersion {
			t.Errorf("Lookup(%q): ok=%v, has Version=%v, want %v", name, ok, e.Version != nil, wantVersion)
		}
	}
}

func profileManifest(t *testing.T, adapter, access string, network bool) error {
	t.Helper()
	data := fmt.Appendf(nil, `{"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":%q}},
		"profiles":{"reviewer":{"adapter":%q,"access":%q,"network":%t}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}}}`,
		t.TempDir(), adapter, access, network)
	_, err := manifest.Parse(data, manifestAdapters())
	return err
}

func TestManifestsAcceptEachAdapterPolicies(t *testing.T) {
	access := []string{workflows.AccessReadOnly, workflows.AccessEdit, workflows.AccessEditAndRun}
	supported := map[string]map[workflows.Policy]bool{
		agents.Fake:  nil, // every pair
		agents.Codex: {},
		claude.Name:  {},
	}
	for _, p := range codex.Policies() {
		supported[agents.Codex][p] = true
	}
	for _, p := range claude.Policies() {
		supported[claude.Name][p] = true
	}
	for adapter, pairs := range supported {
		for _, a := range access {
			for _, network := range []bool{false, true} {
				err := profileManifest(t, adapter, a, network)
				want := pairs == nil || pairs[workflows.Policy{Access: a, Network: network}]
				if want && err != nil {
					t.Errorf("%s %s network=%t rejected: %v", adapter, a, network, err)
				}
				if !want {
					requireUnsupported(t, err, adapter, a, network)
				}
			}
		}
	}
}

func requireUnsupported(t *testing.T, err error, adapter, access string, network bool) {
	t.Helper()
	var errs manifest.Errors
	if !errors.As(err, &errs) || len(errs) != 1 || errs[0].Code != manifest.CodeUnsupported ||
		(errs[0].Path != "profiles.reviewer.access" && errs[0].Path != "profiles.reviewer.network") ||
		!strings.Contains(errs[0].Message, adapter) {
		t.Errorf("%s %s network=%t: err = %v, want one unsupported error at the profile policy", adapter, access, network, err)
	}
}

func TestManifestsRejectNativeShell(t *testing.T) {
	data := fmt.Appendf(nil, `{"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":%q}},
		"profiles":{"reviewer":{"adapter":"codex","native":{"shell":"workspace"}}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}}}`, t.TempDir())
	_, err := manifest.Parse(data, manifestAdapters())
	var errs manifest.Errors
	if !errors.As(err, &errs) || len(errs) != 1 || errs[0].Path != "profiles.reviewer.native.shell" ||
		errs[0].Code != manifest.CodeUnsupported || !strings.Contains(errs[0].Message, "access") {
		t.Fatalf("err = %v, want unsupported native.shell naming access", err)
	}
}

func TestAntigravityDoctorRow(t *testing.T) {
	probes := map[string]cli.AdapterProbe{antigravity.Name: {Version: "agy 1.6.1"}}
	row, err := cli.DoctorProfileRow(context.Background(), cliDeps(), workflows.Catalog{}, "review", workflows.Profile{Adapter: antigravity.Name, Access: workflows.AccessReadOnly, Network: true}, probes)
	if err != nil || row["version"] != "agy 1.6.1" || !strings.Contains(row["warning"], "keychain") || !strings.Contains(row["flags"], "run_command") {
		t.Fatalf("row %v, error %v", row, err)
	}
}
