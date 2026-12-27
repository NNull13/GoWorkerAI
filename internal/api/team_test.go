package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestTeamOperatorAndAgentRoutes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	skillDir := filepath.Join(t.TempDir(), "skills", "review")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: review\ndescription: Review changes\n---\nCheck carefully.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gate := gateAgent{started: make(chan agents.Step, 4), release: make(chan struct{})}
	h := hub.New(hub.Deps{
		StateDir:   stateDir,
		SocketPath: filepath.Join(stateDir, "hub.sock"),
		Store:      db,
		Workspace:  stubWorkspace{},
		Specs:      manifest.Adapters{{Name: agents.Fake}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return gate, nil
		},
		NewBroker: func(c workflows.Catalog, a tools.Auditor) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{"script": stubRunner{}}, a)
		},
	})
	handler := NewHandler(h, db, testOperatorToken)

	manifestYAML := `
apiVersion: goworker/v1
projects:
  app:
    root: /tmp/app
tools:
  - name: task.submit
    kind: hub
    workflows: [wf]
  - name: task.status
    kind: hub
  - name: docs
    kind: mcp
    command: /usr/bin/docs-mcp
    args: [--secret-arg, super-secret-value]
    protocol_version: "2025-03-26"
    mode: brokered
    expose: [search]
    effect: false
    env:
      API_TOKEN: "env:SECRET_ENV_NAME"
skills:
  review:
    path: skills/review
profiles:
  dev:
    adapter: fake
    models: [fake-model-1, fake-model-2]
    model_strategy: rotate
    access: edit
    network: false
    tools: [task.status, docs.search]
    skills: [review]
  ops:
    adapter: fake
    alternates: [{adapter: fake, model: other}]
    adapter_strategy: rotate
    access: read_only
    network: true
    tools: [task.submit]
team:
  zoe:
    profile: ops
    role: Observer
    description: Watches checks and summarizes.
    max_parallel: 2
  ada:
    profile: dev
    role: Engineer
    description: Implements requested changes.
workflows:
  wf:
    projects: [app]
    steps:
      - id: s1
        type: agent
        role: Engineer
      - {id: gate, type: approval, of: [s1]}
`
	manifestFile := filepath.Join(filepath.Dir(filepath.Dir(skillDir)), "goworker.yaml")
	if err := os.WriteFile(manifestFile, []byte(manifestYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := manifest.LoadSnapshot(manifestFile, manifest.Adapters{{Name: agents.Fake}})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := h.Publish(ctx, snap, "none", false)
	if err != nil {
		t.Fatal(err)
	}

	// Operator route: GET /team returns members sorted by name without MCP env/args.
	req := operatorRequest(http.MethodGet, "/team", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /team = %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, forbidden := range []string{"secret-arg", "super-secret-value", "API_TOKEN", "SECRET_ENV_NAME", "docs-mcp"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("GET /team leaked %q in %s", forbidden, body)
		}
	}
	var resp client.TeamResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Members) != 2 {
		t.Fatalf("members = %d, want 2", len(resp.Members))
	}
	ada := resp.Members[0]
	if ada.Name != "ada" || ada.Role != "Engineer" || ada.Profile != "dev" ||
		ada.Adapter != "fake" || ada.Model != "fake-model-1" ||
		ada.Access != "edit" || ada.Network != false ||
		!slices.Equal(ada.Tools, []string{"task.status"}) ||
		!slices.Equal(ada.MCP, []string{"docs"}) ||
		!slices.Equal(ada.Skills, []string{"review"}) {
		t.Fatalf("unexpected ada member: %+v", ada)
	}
	if !slices.Equal(ada.Models, []string{"fake-model-1", "fake-model-2"}) || ada.ModelStrategy != "rotate" ||
		len(ada.ModelState) != 2 || ada.ModelState[0].Model != ada.Model || ada.ModelState[0].State != "available" {
		t.Fatalf("unexpected model projection: %+v", ada)
	}
	if zoe := resp.Members[len(resp.Members)-1]; ada.AdapterStrategy != "" || len(ada.Alternates) > 0 || zoe.AdapterStrategy != "rotate" ||
		!slices.Equal(zoe.Alternates, []client.TeamAlternate{{Adapter: "fake", Model: "other"}}) {
		t.Fatalf("unexpected providers: ada %+v, zoe %+v", ada, zoe)
	}
	if ada.Usage7d.TokensIn != nil || ada.Usage7d.TokensOut != nil || ada.Usage7d.CostMicroUSD != nil {
		t.Fatalf("expected null usage for ada, got %+v", ada.Usage7d)
	}
	if resp.Members[1].Name != "zoe" || resp.Members[1].Network != true {
		t.Fatalf("unexpected zoe member: %+v", resp.Members[1])
	}
	if ada.MaxParallel != 1 || resp.Members[1].MaxParallel != 2 || ada.Running == nil || len(ada.Running) != 0 || ada.Queued == nil || len(ada.Queued) != 0 {
		t.Fatalf("idle member load: ada %+v, zoe %+v", ada, resp.Members[1])
	}

	// Unauthenticated agent route returns 401.
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agent/v1/team", http.NoBody))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /agent/v1/team = %d %s", w.Code, w.Body.String())
	}

	// Start a live attempt to get a valid agent bearer token.
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "app", Inputs: json.RawMessage(`{}`), Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	<-h.Ready()

	var step agents.Step
	select {
	case step = <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent step did not start")
	}
	defer close(gate.release)

	// The role step holds a place on its member while it runs.
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/team", nil))
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if busy := resp.Members[0]; !slices.Equal(busy.Running, []string{"t_0001"}) || len(busy.Queued) != 0 {
		t.Fatalf("busy member load = %+v", busy)
	}

	var tokenFile string
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	rawToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := string(rawToken)

	// Agent bearer token is rejected on operator /team.
	opReq := operatorRequest(http.MethodGet, "/team", nil)
	opReq.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, opReq)
	if w.Code != http.StatusForbidden {
		t.Fatalf("agent on GET /team = %d %s, want 403", w.Code, w.Body.String())
	}

	// Agent route returns exactly {name, role, description} per member.
	agReq := httptest.NewRequest(http.MethodGet, "/agent/v1/team", http.NoBody)
	agReq.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, agReq)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /agent/v1/team = %d %s", w.Code, w.Body.String())
	}
	var raw struct {
		Members []map[string]any `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Members) != 2 {
		t.Fatalf("agent team members = %d, want 2", len(raw.Members))
	}
	wantKeys := []string{"description", "name", "role"}
	for _, m := range raw.Members {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Fatalf("agent team member keys = %v, want %v (member=%v)", keys, wantKeys, m)
		}
	}
	if raw.Members[0]["name"] != "ada" || raw.Members[1]["name"] != "zoe" {
		t.Fatalf("agent team order = %v", raw.Members)
	}
}

func TestSumTeamUsagePerMember(t *testing.T) {
	t.Parallel()
	n := func(v int64) *int64 { return &v }
	report := reading.UsageReport{Attempts: []storage.AttemptUsage{
		{Member: "implementer-claude", Profile: "claude", TokensIn: n(100), TokensOut: n(10)},
		{Member: "frontend", Profile: "claude", TokensIn: n(5), TokensOut: n(1)},
		{Member: "implementer-claude", Profile: "claude", TokensIn: n(50)},
		{Profile: "claude", TokensIn: n(999)},
		{Profile: "solo", TokensIn: n(7)},
		{Profile: "none", TokensIn: n(3)},
	}}
	profileOf := map[string]string{"implementer-claude": "claude", "frontend": "claude", "reviewer": "solo"}
	got := sumTeamUsage(report, profileOf)
	tests := []struct {
		member  string
		wantIn  int64
		wantOut int64
	}{
		{"implementer-claude", 150, 10},
		{"frontend", 5, 1},
		{"reviewer", 7, 0},
	}
	for _, tt := range tests {
		usage := got[tt.member]
		if usage.TokensIn == nil || *usage.TokensIn != tt.wantIn {
			t.Errorf("%s tokens in = %v, want %d", tt.member, usage.TokensIn, tt.wantIn)
		}
		if tt.wantOut == 0 && usage.TokensOut != nil || tt.wantOut != 0 && (usage.TokensOut == nil || *usage.TokensOut != tt.wantOut) {
			t.Errorf("%s tokens out = %v, want %d", tt.member, usage.TokensOut, tt.wantOut)
		}
	}
	if len(got) != 3 {
		t.Errorf("members with usage = %d, want 3", len(got))
	}
}
