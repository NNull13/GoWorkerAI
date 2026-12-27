package hubtest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// SubmitTestHub publishes a manifest where profile member runs workflow wf and
// may launch workflow child, and returns the running parent task, another
// queued task, and the parent's catalog.
func SubmitTestHub(t *testing.T, submitTool string) (*hub.Hub, *sqlite.Store, tasks.Task, tasks.Task, workflows.Catalog) {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}, "web": {"root": "/tmp/web"}, "private": {"root": "/tmp/private"}},
		"tools": [` + submitTool + `],
		"profiles": {
			"member": {"adapter": "fake", "access": "read_only", "tools": ["task.submit"]},
			"worker": {"adapter": "fake"}
		},
		"workflows": {
			"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "member", "prompt": "do it"}]},
			"child": {"projects": ["proj", "web", "private"], "inputs": {"n": {"type": "string", "max_bytes": 8}},
				"steps": [{"id": "work", "type": "agent", "profile": "worker"}, {"id": "ok", "type": "approval", "of": ["work"]}]},
			"other": {"projects": ["proj"], "steps": [{"id": "work", "type": "agent", "profile": "worker"}, {"id": "ok", "type": "approval", "of": ["work"]}]}
		}
	}`)
	h := hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Specs: Adapters()})
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := h.Catalog(rev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: Signature}); err != nil {
		t.Fatal(err)
	}
	parent, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: Signature})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, parent, other, catalog
}

func ChildInputs(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"n":"%d"}`, n))
}

func BindTestSession(t *testing.T, h *hub.Hub, task tasks.Task, catalog workflows.Catalog) sessions.AgentSession {
	t.Helper()
	return BindTestProfile(t, h, task, catalog, "member")
}

func BindTestProfile(t *testing.T, h *hub.Hub, task tasks.Task, catalog workflows.Catalog, profile string) sessions.AgentSession {
	t.Helper()
	_, _, cleanup, err := h.Start(task, t.TempDir(), catalog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(h.BindProfile(t.Context(), task, profile))
	sess, ok := h.AgentSessionForAttempt(task.ID, task.AttemptID)
	if !ok {
		t.Fatal("expected live attempt")
	}
	return sess
}

const autonomySubmitConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"agent":{"adapter":"fake","access":"edit"}},
	"workflows":{"demo":{"projects":["repo"],"inputs":{"n":{"type":"string","max_bytes":20}},"steps":[
		{"id":"implement","type":"agent","profile":"agent","context":{"touches_input":"n"}}
	]}}
}`

func AutonomySubmitHub(t *testing.T) (*hub.Hub, storage.Store, tasks.Task) {
	t.Helper()
	db := OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Specs: Adapters()})
	if _, err := h.Publish(t.Context(), []byte(autonomySubmitConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, parent
}

func ChildRequest(parent tasks.Task, n int) storage.Request {
	return storage.Request{Workflow: "demo", Project: "repo", Source: "agent", ParentTaskID: parent.ID,
		Inputs: json.RawMessage(fmt.Sprintf(`{"n":"%d"}`, n))}
}
