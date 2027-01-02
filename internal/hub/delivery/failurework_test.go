package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestFailedWorkPreservedBeforeRemoval(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	project := t.TempDir()
	hubtest.FailureGit(t, project, "init", "-q")
	if err := os.WriteFile(filepath.Join(project, "tracked"), []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	hubtest.FailureGit(t, project, "add", ".")
	hubtest.FailureGit(t, project, "commit", "-qm", "base")
	h.Deliverer.Workspaces = gitws.New()
	workspace := h.Deliverer.Files.Workspace(task.ID)
	artifacts := h.Deliverer.Files.TaskArtifacts(task.ID)
	if _, err := h.Deliverer.Workspaces.Ensure(ctx, project, workspace, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Deliverer.Workspaces.Base(ctx, project, workspace, artifacts); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"tracked": "after\n", "new": "new work\n"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h.Complete(task, project, tasks.Failed, errors.New("agent failed"))
	if _, err := os.Stat(workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace remains: %v", err)
	}
	saved, err := os.ReadFile(filepath.Join(artifacts, "partial-work.diff"))
	if err != nil {
		t.Fatal(err)
	}
	events, err := db.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %v: %v", events, err)
	}
	var payload struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(events[0].Data, &payload); err != nil || payload.Path != "artifacts/"+task.ID+"/partial-work.diff" {
		t.Fatalf("payload %+v: %v", payload, err)
	}
	patch := filepath.Join(t.TempDir(), "patch.diff")
	if err := os.WriteFile(patch, saved, 0600); err != nil {
		t.Fatal(err)
	}
	hubtest.FailureGit(t, project, "apply", "--check", patch)
	if !strings.Contains(string(saved), "new work") || !strings.Contains(string(saved), "+after") {
		t.Fatalf("missing changes: %s", saved)
	}
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Failed || got.Reason != "agent failed" {
		t.Fatalf("task %+v: %v", got, err)
	}
}

// What a patch cannot hold stays on a branch, and the project goes on.
func TestFailedWorkTooLargeStaysOnABranch(t *testing.T) {
	ctx := t.Context()
	db, h, task := hubtest.OpenCapTestTask(t)
	project := t.TempDir()
	hubtest.FailureGit(t, project, "init", "-q")
	hubtest.FailureGit(t, project, "commit", "-q", "--allow-empty", "-m", "base")
	h.Deliverer.Workspaces = gitws.New()
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if _, err := h.Deliverer.Workspaces.Ensure(ctx, project, workspace, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Deliverer.Workspaces.Base(ctx, project, workspace, h.Deliverer.Files.TaskArtifacts(task.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "data.csv"), []byte(strings.Repeat("row\n", 2<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Complete(task, project, tasks.Failed, errors.New("agent failed"))
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Failed {
		t.Fatalf("task %+v: %v", got, err)
	}
	events, err := db.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"branch":"goworker/`+task.ID+`-recovered"`) {
		t.Fatalf("events %v: %v", events, err)
	}
	hubtest.FailureGit(t, project, "cat-file", "-e", "goworker/"+task.ID+"-recovered:data.csv")
}

func TestFailedWorkMissingBaseInterrupts(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	h.Deliverer.Workspaces = gitws.New()
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	h.Complete(task, "project", tasks.Failed, errors.New("agent failed"))
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Interrupted || !strings.Contains(got.Reason, "agent failed") {
		t.Fatalf("task %+v: %v", got, err)
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal(err)
	}
}

func TestFailedWorkMissingAndEmpty(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	h.Deliverer.Workspaces = hubtest.StubWorkspace{}
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if err := h.PreserveFailedWork(ctx, task, "project", workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.PreserveFailedWork(ctx, task, "project", workspace); err != nil {
		t.Fatal(err)
	}
	events, err := db.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 0 {
		t.Fatalf("events %v: %v", events, err)
	}
}

func TestFailedWorkSweepRetainsWorkspaceOnCaptureFailure(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	h.Deliverer.Workspaces = gitws.New()
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, task.ID, task.AttemptID, tasks.Failed, "failed", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := h.CleanupTerminal(ctx, nil); err == nil {
		t.Fatal("expected cleanup error")
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal(err)
	}
}

func TestFailedWorkRetryDoesNotDuplicateEvent(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	h.Deliverer.Workspaces = hubtest.StubWorkspace{Diff: []byte("patch")}
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.PreserveFailedWork(ctx, task, "project", workspace); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %v: %v", events, err)
	}
}

type failingPartialEventStore struct{ storage.Store }

func (s failingPartialEventStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	if event.Kind == tasks.PartialWorkSaved {
		return storage.ErrDiskFull
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestFailedWorkEventFailureInterrupts(t *testing.T) {
	ctx := context.Background()
	db, h, task := hubtest.OpenCapTestTask(t)
	next, err := db.Submit(ctx, task.Revision, storage.Request{Workflow: task.Workflow, Project: task.Project, Signature: hubtest.Signature})
	if err != nil {
		t.Fatal(err)
	}
	h.Deliverer.Store = failingPartialEventStore{db}
	h.Deliverer.Workspaces = hubtest.StubWorkspace{Diff: []byte("patch")}
	workspace := h.Deliverer.Files.Workspace(task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	h.Complete(task, "project", tasks.Failed, errors.New("agent failed"))
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Interrupted || !strings.Contains(got.Reason, "agent failed") {
		t.Fatalf("task %+v: %v", got, err)
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal(err)
	}
	status, err := db.HubStatus(ctx)
	if err != nil || status.Paused || len(status.Held) != 0 {
		t.Fatalf("hub status = %+v, %v", status, err)
	}
	if err := db.ResumeRecovery(ctx, false); err != nil {
		t.Fatal(err)
	}
	if claimed, err := db.Claim(ctx); err != nil || claimed.ID != next.ID {
		t.Fatalf("next claim = %+v, %v, want %s", claimed, err, next.ID)
	}
}

type checkedRemovalWorkspace struct {
	hubtest.StubWorkspace
	t       *testing.T
	db      storage.Store
	taskID  string
	removed bool
}

func (w *checkedRemovalWorkspace) Remove(ctx context.Context, _, _ string) error {
	events, err := w.db.Events(ctx, w.taskID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 1 {
		w.t.Errorf("event before removal = %v: %v", events, err)
	}
	w.removed = true
	return nil
}

func TestFailedWorkSweepRecordsBeforeRemoval(t *testing.T) {
	ctx := context.Background()
	db := hubtest.OpenStore(t)
	rev, err := db.Publish(ctx, "none", []byte(hubtest.RunConfig), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, task.ID, task.AttemptID, tasks.Failed, "failed", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	ws := &checkedRemovalWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("patch")}, t: t, db: db, taskID: task.ID}
	h := hub.New(hub.Deps{Store: db, Workspace: ws, StateDir: state, ArtifactsDir: filepath.Join(state, "artifacts"), Specs: hubtest.Adapters()})
	if err := os.MkdirAll(filepath.Join(state, "workspaces", task.ID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.CleanupTerminal(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !ws.removed {
		t.Fatal("workspace was not removed")
	}
}
