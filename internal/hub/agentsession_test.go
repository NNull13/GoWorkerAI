package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestAgentSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	h := New(Deps{StateDir: dir})
	task := tasks.Task{ID: "t_0001", AttemptID: "attempt-1", Project: "proj"}

	hash, tokenFile, cleanup, err := h.startAgentSession(task, dir, workflows.Catalog{})
	if err != nil {
		t.Fatal(err)
	}
	if tokenFile != filepath.Join(dir, AgentTokenFile) {
		t.Fatalf("tokenFile = %q", tokenFile)
	}
	info, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file mode = %o, want 0600", perm)
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := string(raw)
	if len(token) < 32 {
		t.Fatalf("token too short: %d", len(token))
	}
	revoke := h.bindAgentProfile(t.Context(), task, "reviewer")
	sess, ok := h.AgentSession(token)
	if !ok {
		t.Fatal("expected live session")
	}
	if sess.TaskID != task.ID || sess.AttemptID != task.AttemptID || sess.Profile != "reviewer" || sess.Project != "proj" {
		t.Fatalf("session = %+v", sess)
	}
	// Only the hash is stored in memory, never the raw token.
	h.sessionsMu.Lock()
	if _, exists := h.sessions[hash]; !exists {
		t.Fatal("session hash missing")
	}
	h.sessionsMu.Unlock()

	if _, ok := h.AgentSession("unknown-token"); ok {
		t.Fatal("unknown token matched a session")
	}
	revoke()
	cleanup()
	if _, ok := h.AgentSession(token); ok {
		t.Fatal("revoked token still matched a session")
	}
	if _, err := os.Stat(tokenFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file still exists: %v", err)
	}
}

func TestAgentToolsFilterAndDescribe(t *testing.T) {
	catalog := workflows.Catalog{
		Profiles: map[string]workflows.Profile{
			"member": {Tools: []string{"allowed", "mcp.read", "direct.read"}},
		},
		Tools: []workflows.Tool{
			{Name: "allowed", Kind: "script", InputSchema: map[string]any{"type": "object"}},
			{Name: "secret", Kind: "script"},
			{Name: "mcp", Kind: "mcp", Mode: "brokered", Expose: []string{"read", "write"}},
			{Name: "direct", Kind: "mcp", Mode: "direct", Expose: []string{"read", "write"}},
		},
	}
	h := New(Deps{StateDir: t.TempDir()})
	sess := bindTestSession(t, h, tasks.Task{ID: "t_1", AttemptID: "attempt"}, catalog)

	all, err := h.AgentTools(sess, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Name != "allowed" || all[1].Name != "mcp.read" {
		t.Fatalf("tools = %+v", all)
	}
	filtered, err := h.AgentTools(sess, "mcp")
	if err != nil || len(filtered) != 1 || filtered[0].Name != "mcp.read" {
		t.Fatalf("filtered = %+v, %v", filtered, err)
	}
	directQuery, err := h.AgentTools(sess, "direct")
	if err != nil || len(directQuery) != 0 {
		t.Fatalf("direct query = %+v, %v", directQuery, err)
	}
	desc, err := h.AgentDescribeTool(t.Context(), sess, "allowed")
	if err != nil || desc.InputSchema["type"] != "object" {
		t.Fatalf("describe = %+v, %v", desc, err)
	}
	if _, err := h.AgentDescribeTool(t.Context(), sess, "secret"); !errors.Is(err, tools.ErrNotGranted) {
		t.Fatalf("secret describe err = %v", err)
	}
	if _, err := h.AgentDescribeTool(t.Context(), sess, "direct.read"); !errors.Is(err, tools.ErrNotGranted) {
		t.Fatalf("direct describe err = %v", err)
	}
	help, err := h.AgentHelp(sess)
	if err != nil || help.Member != "member" || len(help.Tools) != 2 {
		t.Fatalf("help = %+v, %v", help, err)
	}
}

// submitTestHub publishes a manifest where profile member runs workflow wf and
// may launch workflow child, and returns the running parent task, another
// queued task, and the parent's catalog.
func submitTestHub(t *testing.T, submitTool string) (*Hub, *sqlite.Store, tasks.Task, tasks.Task, workflows.Catalog) {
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
	h := New(Deps{Store: db, StateDir: t.TempDir(), Specs: testAdapters()})
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := h.catalog(rev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	parent, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, parent, other, catalog
}

func childInputs(n int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"n":"%d"}`, n))
}

func TestAgentSubmitsToOtherProjects(t *testing.T) {
	ctx := t.Context()
	h, _, parent, _, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"], "projects": ["web"]}`)
	sess := bindTestSession(t, h, parent, catalog)
	ids := map[string]bool{}
	for project, want := range map[string]string{"": "proj", "web": "web"} {
		child, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Project: project, Inputs: childInputs(1)})
		if err != nil || child.Project != want || child.ParentID != parent.ID || child.Deduplicated {
			t.Fatalf("project %q: child = %+v, %v; want project %s", project, child, err, want)
		}
		ids[child.ID] = true
	}
	if len(ids) != 2 {
		t.Fatalf("children = %v; the same request in two projects is two tasks", ids)
	}
	if own, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Project: "proj", Inputs: childInputs(1)}); err != nil || !own.Deduplicated {
		t.Fatalf("own project by name = %+v, %v; want the first child", own, err)
	}
	if _, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Project: "private", Inputs: childInputs(1)}); !errors.Is(err, tools.ErrNotGranted) {
		t.Fatalf("project that the grant does not list: %v", err)
	}
}

func TestAgentFollowUpsStatusAndNotes(t *testing.T) {
	ctx := context.Background()
	h, db, parent, other, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	sess := bindTestSession(t, h, parent, catalog)

	var children []string
	for i := range AgentFollowUpLimit {
		child, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Inputs: childInputs(i)})
		if err != nil {
			t.Fatalf("follow-up %d: %v", i, err)
		}
		if child.Deduplicated || child.ParentID != parent.ID || child.Source != "agent" {
			t.Fatalf("follow-up %d = %+v", i, child)
		}
		children = append(children, child.ID)
	}
	// A retried identical call returns the first child, even at the limit.
	retried, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Inputs: childInputs(0)})
	if err != nil || !retried.Deduplicated || retried.ID != children[0] || retried.ParentID != parent.ID {
		t.Fatalf("retried follow-up = %+v, %v", retried, err)
	}
	if _, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Inputs: childInputs(AgentFollowUpLimit)}); !errors.Is(err, storage.ErrConflict) || !errors.Is(err, ErrFollowUpLimit) {
		t.Fatalf("4th follow-up err = %v", err)
	}
	launched, err := db.Children(ctx, parent.ID)
	if err != nil || !slices.Equal(launched, children) {
		t.Fatalf("children = %v, %v; want %v", launched, err, children)
	}
	followUps, err := db.Events(ctx, parent.ID, tasks.AgentFollowUp)
	if err != nil || len(followUps) != AgentFollowUpLimit {
		t.Fatalf("agent_followup events = %d, %v", len(followUps), err)
	}

	got, source, err := h.AgentTaskStatus(ctx, sess, parent.ID)
	if err != nil || got.ID != parent.ID || source != "" {
		t.Fatalf("own status = %+v %q %v", got, source, err)
	}
	got, source, err = h.AgentTaskStatus(ctx, sess, children[0])
	if err != nil || got.ID != children[0] || source != "agent/"+parent.ID {
		t.Fatalf("child status = %+v %q %v", got, source, err)
	}
	if _, _, err := h.AgentTaskStatus(ctx, sess, other.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("other task err = %v", err)
	}

	if err := h.AgentAddNote(ctx, sess, "hello note"); err != nil {
		t.Fatal(err)
	}
	if err := h.AgentAddNote(ctx, sess, strings.Repeat("a", MaxAgentNoteBytes+1)); err == nil {
		t.Fatal("oversized note accepted")
	}
	notes, err := db.Events(ctx, parent.ID, tasks.AgentNote)
	if err != nil || len(notes) != 1 || !strings.Contains(string(notes[0].Data), "hello note") {
		t.Fatalf("notes = %+v, %v", notes, err)
	}
}

func TestAgentSubmitTaskRequiresGrant(t *testing.T) {
	ctx := t.Context()
	cases := []struct {
		name, tool, profile, workflow string
	}{
		{"no grant", `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`, "worker", "child"},
		{"unlisted workflow", `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`, "member", "other"},
		{"refused definition", `{"name": "task.submit", "kind": "hub"}`, "member", "child"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			h, db, parent, _, catalog := submitTestHub(t, tt.tool)
			sess := bindTestProfile(t, h, parent, catalog, tt.profile)
			if _, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: tt.workflow, Inputs: childInputs(1)}); !errors.Is(err, tools.ErrNotGranted) {
				t.Fatalf("err = %v, want not granted", err)
			}
			if launched, err := db.Children(ctx, parent.ID); err != nil || len(launched) != 0 {
				t.Fatalf("children = %v, %v", launched, err)
			}
		})
	}
}

func TestAgentSubmitTaskMaxChildren(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rails string // published after the parent started
		want  int
	}{
		{"the tool", `{}`, 5},
		{"lower rails", `{"budgets": {"children_per_objective": 2}}`, 2},
		{"higher rails", `{"budgets": {"children_per_objective": 9}}`, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			h, db, parent, _, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"], "max_children": 5}`)
			sess := bindTestSession(t, h, parent, catalog)
			active, err := db.Active(ctx)
			if err != nil {
				t.Fatal(err)
			}
			config := strings.Replace(string(active.Data), "{", `{"rails":`+tt.rails+",", 1)
			if _, err := h.Publish(ctx, []byte(config), active.ID, true); err != nil {
				t.Fatal(err)
			}
			for i := range tt.want {
				if _, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Inputs: childInputs(i)}); err != nil {
					t.Fatalf("child %d: %v", i, err)
				}
			}
			if _, err := h.AgentSubmitTask(ctx, sess, AgentLaunch{Workflow: "child", Inputs: childInputs(tt.want)}); !errors.Is(err, ErrFollowUpLimit) {
				t.Fatalf("child over the limit = %v", err)
			}
		})
	}
}

// A submission refused while autonomy is paused names the agent that sent it.
func TestRefusedAgentSubmissionNamesTheAgent(t *testing.T) {
	h, db, parent, _, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	sess := bindTestSession(t, h, parent, catalog)
	if err := h.PauseAutonomy(t.Context(), "incident"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AgentSubmitTask(t.Context(), sess, AgentLaunch{Workflow: "child", Inputs: childInputs(1)}); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("submit = %v, want autonomy paused", err)
	}
	events, err := db.Events(t.Context(), parent.ID, tasks.RailBlockedAdmission)
	if err != nil || len(events) != 1 {
		t.Fatalf("refusal events = %+v, %v", events, err)
	}
	var data struct {
		Reason string      `json:"reason"`
		Actor  tasks.Actor `json:"actor"`
	}
	if err := json.Unmarshal(events[0].Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Reason != workflows.CodeAutonomyPaused || data.Actor != (tasks.Actor{Kind: tasks.ActorAgent, Name: parent.ID}) {
		t.Fatalf("refusal = %s", events[0].Data)
	}
}

func TestAgentSubmitTaskAfterInvocation(t *testing.T) {
	h, db, parent, _, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	_, _, cleanup, err := h.startAgentSession(parent, t.TempDir(), catalog)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	revoke := h.bindAgentProfile(t.Context(), parent, "member")
	sess, ok := h.AgentSessionForAttempt(parent.ID, parent.AttemptID)
	if !ok {
		t.Fatal("expected live attempt")
	}
	revoke()
	if _, err := h.AgentSubmitTask(t.Context(), sess, AgentLaunch{Workflow: "child", Inputs: childInputs(1)}); !errors.Is(err, ErrAgentSession) {
		t.Fatalf("err = %v, want ended session", err)
	}
	if launched, err := db.Children(t.Context(), parent.ID); err != nil || len(launched) != 0 {
		t.Fatalf("children = %v, %v", launched, err)
	}
}

func bindTestSession(t *testing.T, h *Hub, task tasks.Task, catalog workflows.Catalog) AgentSession {
	t.Helper()
	return bindTestProfile(t, h, task, catalog, "member")
}

func bindTestProfile(t *testing.T, h *Hub, task tasks.Task, catalog workflows.Catalog, profile string) AgentSession {
	t.Helper()
	_, _, cleanup, err := h.startAgentSession(task, t.TempDir(), catalog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(h.bindAgentProfile(t.Context(), task, profile))
	sess, ok := h.AgentSessionForAttempt(task.ID, task.AttemptID)
	if !ok {
		t.Fatal("expected live attempt")
	}
	return sess
}
