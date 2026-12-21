package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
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
	desc, err := h.AgentDescribeTool(sess, "allowed")
	if err != nil || desc.InputSchema["type"] != "object" {
		t.Fatalf("describe = %+v, %v", desc, err)
	}
	if _, err := h.AgentDescribeTool(sess, "secret"); !errors.Is(err, tools.ErrNotGranted) {
		t.Fatalf("secret describe err = %v", err)
	}
	if _, err := h.AgentDescribeTool(sess, "direct.read"); !errors.Is(err, tools.ErrNotGranted) {
		t.Fatalf("direct describe err = %v", err)
	}
	help, err := h.AgentHelp(sess)
	if err != nil || help.Member != "member" || len(help.Tools) != 2 {
		t.Fatalf("help = %+v, %v", help, err)
	}
}

func TestAgentFollowUpsStatusAndNotes(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}},
		"profiles": {"member": {"adapter": "fake", "access": "read_only"}},
		"workflows": {"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "member", "prompt": "do it"}]}}
	}`)
	h := New(Deps{Store: db, StateDir: t.TempDir(), Specs: testAdapters()})
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	sess := bindTestSession(t, h, parent, workflows.Catalog{})

	var children []string
	for i := range AgentFollowUpLimit {
		child, err := h.AgentSubmitTask(ctx, sess, "wf", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("follow-up %d: %v", i, err)
		}
		children = append(children, child.ID)
	}
	if _, err := h.AgentSubmitTask(ctx, sess, "wf", json.RawMessage(`{}`)); !errors.Is(err, storage.ErrConflict) || !errors.Is(err, ErrFollowUpLimit) {
		t.Fatalf("4th follow-up err = %v", err)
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

func bindTestSession(t *testing.T, h *Hub, task tasks.Task, catalog workflows.Catalog) AgentSession {
	t.Helper()
	_, _, cleanup, err := h.startAgentSession(task, t.TempDir(), catalog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(h.bindAgentProfile(t.Context(), task, "member"))
	sess, ok := h.AgentSessionForAttempt(task.ID, task.AttemptID)
	if !ok {
		t.Fatal("expected live attempt")
	}
	return sess
}
