package main

import (
	"github.com/NNull13/GoWorkerAI/internal/agentmcp"
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/api"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func i64(v int64) *int64 { return &v }

func TestTeamTableGolden(t *testing.T) {
	resp := client.TeamResponse{
		Members: []client.TeamMember{
			{
				Name:        "ada",
				Role:        "Engineer",
				Description: "Implements requested changes.",
				Profile:     "dev",
				Adapter:     "claude",
				Model:       "sonnet",
				Access:      "edit_and_run",
				Network:     false,
				Tools:       []string{"task.status"},
				MCP:         []string{"docs"},
				Skills:      []string{"review"},
				Usage7d:     client.TeamUsage{TokensIn: i64(1200), TokensOut: i64(340), CostMicroUSD: i64(5000)},
			},
			{
				Name:        "zoe",
				Role:        "Observer",
				Description: "Watches checks and summarizes.",
				Profile:     "ops",
				Adapter:     "fake",
				Model:       "",
				Access:      "read_only",
				Network:     true,
				Tools:       []string{},
				MCP:         []string{},
				Skills:      []string{},
			},
		},
	}
	got := cli.FormatTeamTable(resp)
	wantBytes, err := os.ReadFile(filepath.Join("testdata", "team_table.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(wantBytes) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, string(wantBytes))
	}
}

func TestTeamCommandAndAgentTeamOutput(t *testing.T) {
	stateDir, err := os.MkdirTemp("/tmp", "gwt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	socketPath := client.SocketPath(stateDir)
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	listener, err := listenControlSocket(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	agent := liveAgent{started: make(chan agents.Step, 1), release: make(chan struct{})}
	h := hub.New(hub.Deps{
		StateDir:   stateDir,
		SocketPath: socketPath,
		Store:      db,
		Workspace:  testWS{},
		Specs:      manifest.Adapters{{Name: agents.Fake}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return agent, nil
		},
		NewBroker: func(c workflows.Catalog, a tools.Auditor) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{}, a)
		},
	})
	srv := &http.Server{Handler: api.NewHandler(h, db)}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	<-h.Ready()

	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}},
		"tools": [{"name": "task.status", "kind": "hub"}],
		"profiles": {"member": {"adapter": "fake", "access": "read_only", "tools": ["task.status"]}},
		"team": {"ada": {"profile": "member", "role": "Engineer", "description": "Implements changes."}},
		"workflows": {"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "member"}]}}
	}`)
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}

	c := client.New(socketPath)
	t.Cleanup(c.CloseIdleConnections)
	var tableBuf bytes.Buffer
	if err := cli.TeamCommand(ctx, c, nil, &tableBuf); err != nil {
		t.Fatalf("teamCommand: %v", err)
	}
	if !strings.Contains(tableBuf.String(), "NAME") || !strings.Contains(tableBuf.String(), "ada") || !strings.Contains(tableBuf.String(), "task.status") {
		t.Fatalf("unexpected team table:\n%s", tableBuf.String())
	}

	// Start agent step to run `goworker agent team`.
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	var step agents.Step
	select {
	case step = <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent step did not start")
	}
	defer close(agent.release)

	var tokenFile string
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	t.Setenv("GOWORKER_SOCKET", socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := agentmcp.Run(ctx, []string{"team"})
	_ = w.Close()
	os.Stdout = old
	var agentBuf bytes.Buffer
	_, _ = agentBuf.ReadFrom(r)
	_ = r.Close()
	if runErr != nil {
		t.Fatalf("agent team: %v", runErr)
	}

	var parsed struct {
		Members []map[string]any `json:"members"`
	}
	if err := json.Unmarshal(agentBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid agent team json: %v\n%s", err, agentBuf.String())
	}
	if len(parsed.Members) != 1 {
		t.Fatalf("members = %d, want 1", len(parsed.Members))
	}
	keys := make([]string, 0, len(parsed.Members[0]))
	for k := range parsed.Members[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"description", "name", "role"}
	if !slices.Equal(keys, want) {
		t.Fatalf("agent team keys = %v, want %v", keys, want)
	}
}
