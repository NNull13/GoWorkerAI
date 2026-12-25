//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/antigravity"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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

func TestDaemonBrokerRoutesFollowUpsToOwningAttempt(t *testing.T) {
	state := t.TempDir()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	agent := liveAgent{started: make(chan agents.Step, 2), release: make(chan struct{})}
	var app *hub.Hub
	deps := daemonDeps(state)
	app = hub.New(hub.Deps{
		Store: db, Workspace: testWS{}, StateDir: state, Specs: deps.Specs,
		BrokerFactory: deps.NewBrokerForHub(func() *hub.Hub { return app }),
		NewAgent:      func(string, agents.Options) (agents.Agent, error) { return agent, nil },
	})
	config := []byte(`{
  "apiVersion":"goworker/v1","max_slots":2,
  "projects":{"repo":{"root":"/repo","max_parallel":2}},
  "tools":[{"name":"task.status","kind":"hub"},{"name":"task.submit","kind":"hub","workflows":["child"]}],
  "profiles":{"member":{"adapter":"fake","tools":["task.status","task.submit"]},"worker":{"adapter":"fake"}},
  "workflows":{
   "demo":{"projects":["repo"],"steps":[{"id":"work","type":"agent","profile":"member"}]},
   "child":{"projects":["repo"],"inputs":{"n":{"type":"integer"}},"steps":[{"id":"work","type":"agent","profile":"worker"},{"id":"ok","type":"approval","of":["work"]}]}
  }
 }`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := app.Publish(ctx, config, "none", true); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := app.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	defer func() {
		cancel()
		close(agent.release)
		if err := <-done; err != nil {
			t.Errorf("run hub: %v", err)
		}
	}()
	live := make([]sessions.AgentSession, 0, 2)
	for range 2 {
		select {
		case step := <-agent.started:
			task, err := db.Get(ctx, filepath.Base(step.Workspace))
			if err != nil {
				t.Fatal(err)
			}
			session, ok := app.AgentSessionForAttempt(task.ID, task.AttemptID)
			if !ok {
				t.Fatalf("missing session for %s", task.ID)
			}
			live = append(live, session)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// The first parent launches through the broker, the second through the agent route.
	submitted, err := app.CallTool(ctx, live[0], "task.submit", json.RawMessage(`{"workflow":"child","inputs":{"n":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	var launched struct {
		ID, Source   string
		ParentID     string `json:"parent_id"`
		Deduplicated bool
	}
	if err := json.Unmarshal(submitted.Output, &launched); err != nil || launched.ParentID != live[0].TaskID || launched.Source != "agent/"+live[0].TaskID || launched.Deduplicated {
		t.Fatalf("broker submit = %s %v", submitted.Output, err)
	}
	retried, err := app.CallTool(ctx, live[0], "task.submit", json.RawMessage(`{"workflow":"child","inputs":{"n":1}}`))
	if err != nil || !strings.Contains(string(retried.Output), `"deduplicated":true`) || !strings.Contains(string(retried.Output), launched.ID) {
		t.Fatalf("retried broker submit = %s %v", retried.Output, err)
	}
	if _, err := app.CallTool(ctx, live[0], "task.submit", json.RawMessage(`{"workflow":"demo","inputs":{}}`)); !errors.Is(err, tools.ErrInvalidInput) {
		t.Fatalf("unlisted broker submit err = %v", err)
	}
	second, err := app.AgentSubmitTask(ctx, live[1], sessions.AgentLaunch{Workflow: "child", Inputs: json.RawMessage(`{"n":2}`)})
	if err != nil {
		t.Fatal(err)
	}
	for i, session := range live {
		childID := launched.ID
		if i == 1 {
			childID = second.ID
		}
		input := fmt.Appendf(nil, `{"id":%q}`, childID)
		result, err := app.CallTool(ctx, session, "task.status", input)
		if err != nil {
			t.Fatal(err)
		}
		var status struct{ ID, Source string }
		if err := json.Unmarshal(result.Output, &status); err != nil || status.ID != childID || status.Source != "agent/"+session.TaskID {
			t.Fatalf("follow-up result = %s %v", result.Output, err)
		}
		if result, err := app.CallTool(ctx, live[1-i], "task.status", input); err == nil {
			t.Fatalf("other attempt inspected child %s: %s", childID, result.Output)
		}
	}
}
