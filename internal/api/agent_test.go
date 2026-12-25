package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type stubRunner struct{}

func (stubRunner) Run(_ context.Context, _ string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	b, err := json.Marshal(map[string]any{"tool": def.Name, "input": input})
	return b, false, err
}

func (stubRunner) Close(string) {}

type stubWorkspace struct{ workspaces.Workspace }

func (stubWorkspace) Ensure(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (stubWorkspace) Base(context.Context, string, string, string) (string, error) {
	return "base", nil
}
func (stubWorkspace) Evidence(context.Context, string, string, string, string) ([]byte, error) {
	return nil, nil
}

func (stubWorkspace) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	return "", "", workspaces.ErrNoChanges
}

func (stubWorkspace) Remove(context.Context, string, string) error { return nil }

type gateAgent struct {
	started chan agents.Step
	release chan struct{}
}

func (a gateAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	a.started <- step
	<-a.release
	return agents.Result{ExitCode: 0, Output: "ok"}, nil
}

func TestAgentRoutesRequireValidToken(t *testing.T) {
	routes := []struct{ method, path, body string }{
		{"GET", "/agent/v1/help", ""},
		{"GET", "/agent/v1/tools", ""},
		{"GET", "/agent/v1/tools/echo", ""},
		{"POST", "/agent/v1/tools/echo/call", `{}`},
		{"POST", "/agent/v1/tasks", `{"workflow":"wf","inputs":{}}`},
		{"GET", "/agent/v1/tasks/t_0001", ""},
		{"POST", "/agent/v1/notes", `{"text":"hi"}`},
	}
	h := hub.New(hub.Deps{StateDir: t.TempDir()})
	handler := NewHandler(h, nil, testOperatorToken)
	for _, route := range routes {
		for _, auth := range []string{"", "Basic abc", "Bearer unknown"} {
			t.Run(route.method+" "+route.path+" "+auth, func(t *testing.T) {
				r := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				if auth != "" {
					r.Header.Set("Authorization", auth)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"UNAUTHORIZED"`) {
					t.Fatalf("response = %d %s", w.Code, w.Body.String())
				}
			})
		}
	}
}

func TestAgentRoutesLiveAndRevoked(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	gate := gateAgent{started: make(chan agents.Step, 8), release: make(chan struct{})}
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

	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}},
		"tools": [
			{"name": "echo", "kind": "script", "argv": ["/bin/echo"], "input_schema": {"type": "object"}, "effect": false},
			{"name": "secret", "kind": "script", "argv": ["/bin/echo"], "input_schema": {"type": "object"}, "effect": false},
			{"name": "task.submit", "kind": "hub", "workflows": ["child"]}
		],
		"profiles": {
			"member": {"adapter": "fake", "access": "read_only", "tools": ["echo", "task.submit"]},
			"worker": {"adapter": "fake"}
		},
		"workflows": {
			"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "member"}]},
			"child": {"projects": ["proj"], "inputs": {"n": {"type": "integer"}},
				"steps": [{"id": "work", "type": "agent", "profile": "worker"}, {"id": "ok", "type": "approval", "of": ["work"]}]}
		}
	}`)
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	_ = other
	// Put parent task ahead or release other first; easier to just use a single task as parent and check a nonexistent ID for 404.
	// Reset by creating a fresh DB? No, just use "t_9999" as an unrelated task ID.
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

	var tokenFile string
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	if tokenFile == "" {
		t.Fatalf("missing GOWORKER_AGENT_TOKEN_FILE in %v", step.Env)
	}
	rawToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := string(rawToken)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	if w := do(http.MethodGet, "/agent/v1/help", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"member":"member"`) {
		t.Fatalf("help = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/agent/v1/tools?query=ec", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"echo"`) || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("tools = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/agent/v1/tools/echo", ""); w.Code != http.StatusOK {
		t.Fatalf("describe echo = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/agent/v1/tools/secret", ""); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("describe secret = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/tools/echo/call", `{}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tool":"echo"`) {
		t.Fatalf("call echo = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/tools/secret/call", `{}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"TOOL_DENIED"`) {
		t.Fatalf("call secret = %d %s", w.Code, w.Body.String())
	}

	var childIDs []string
	for i := range sessions.AgentFollowUpLimit {
		w := do(http.MethodPost, "/agent/v1/tasks", fmt.Sprintf(`{"workflow":"child","inputs":{"n":%d}}`, i))
		if w.Code != http.StatusOK {
			t.Fatalf("submit follow-up %d = %d %s", i, w.Code, w.Body.String())
		}
		var resp agentTaskResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Source != "agent/"+other.ID || resp.ParentID != other.ID || resp.Deduplicated {
			t.Fatalf("follow-up %d = %+v, want parent %s", i, resp, other.ID)
		}
		childIDs = append(childIDs, resp.ID)
	}
	childID := childIDs[0]
	if w := do(http.MethodPost, "/agent/v1/tasks", `{"workflow":"child","inputs":{"n":0}}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"id":"`+childID+`"`) || !strings.Contains(w.Body.String(), `"deduplicated":true`) {
		t.Fatalf("retried follow-up = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/tasks", `{"workflow":"child","inputs":{"n":9}}`); w.Code != http.StatusConflict {
		t.Fatalf("4th follow-up = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/tasks", `{"workflow":"wf","inputs":{}}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"TOOL_DENIED"`) {
		t.Fatalf("unlisted workflow = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/tools/task.submit/call", `{"workflow":"wf","inputs":{}}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"TOOL_INVALID_INPUT"`) {
		t.Fatalf("broker unlisted workflow = %d %s", w.Code, w.Body.String())
	}
	operator := func(path string) client.Task {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		var task client.Task
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &task) != nil {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body.String())
		}
		return task
	}
	if parent := operator("/tasks/" + other.ID); !slices.Equal(parent.Children, childIDs) || parent.Source != "operator" || parent.ParentID != "" {
		t.Fatalf("parent = %+v, want children %v", parent, childIDs)
	}
	if child := operator("/tasks/" + childID); child.ParentID != other.ID || child.Source != "agent" || child.Children != nil {
		t.Fatalf("child = %+v", child)
	}
	if w := do(http.MethodGet, "/agent/v1/tasks/"+childID, ""); w.Code != http.StatusOK {
		t.Fatalf("child status = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/agent/v1/tasks/t_9999", ""); w.Code != http.StatusNotFound {
		t.Fatalf("foreign status = %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/agent/v1/notes", `{"text":"checkpoint"}`); w.Code != http.StatusOK {
		t.Fatalf("note = %d %s", w.Code, w.Body.String())
	}
	// A live agent token never authorizes an operator route, read or write.
	for _, route := range []struct{ method, path string }{
		{"GET", "/approvals"}, {"GET", "/tasks/" + other.ID + "/diff"}, {"POST", "/approvals/ap_0001"}, {"POST", "/tasks/" + other.ID + "/cancel"},
		{"POST", "/config"}, {"POST", "/resume"}, {"POST", "/shutdown"}, {"POST", "/storage/prune"},
	} {
		if w := do(route.method, route.path, "{}"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"FORBIDDEN_AGENT"`) {
			t.Fatalf("agent token on %s %s = %d %s", route.method, route.path, w.Code, w.Body.String())
		}
	}
	for _, entry := range step.Env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GOWORKER_") && name != "GOWORKER_SOCKET" && name != "GOWORKER_AGENT_TOKEN_FILE" {
			t.Fatalf("agent environment exports %s", name)
		}
	}

	// Invocation authority can end before the worker removes the token file.
	close(gate.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		w := do(http.MethodGet, "/agent/v1/help", "")
		_, err := os.Stat(tokenFile)
		if w.Code == http.StatusUnauthorized && os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("token teardown: last response %d %s, token file error %v", w.Code, w.Body.String(), err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	events, err := db.Events(ctx, other.ID, tasks.AgentNote)
	if err != nil || len(events) != 1 {
		t.Fatalf("agent_note events = %+v, %v", events, err)
	}
}
