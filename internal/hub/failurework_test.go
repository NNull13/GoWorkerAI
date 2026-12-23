package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func failureGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestFailedWorkPreservedBeforeRemoval(t *testing.T) {
	ctx := context.Background()
	db, h, task := openCapTestTask(t)
	project := t.TempDir()
	failureGit(t, project, "init", "-q")
	if err := os.WriteFile(filepath.Join(project, "tracked"), []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	failureGit(t, project, "add", ".")
	failureGit(t, project, "commit", "-qm", "base")
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = gitws.New()
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	artifacts := filepath.Join(h.artifactsDir, task.ID)
	if _, err := h.ws.Ensure(ctx, project, workspace, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ws.Base(ctx, project, workspace, artifacts); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"tracked": "after\n", "new": "new work\n"} {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h.complete(task, project, tasks.Failed, errors.New("agent failed"))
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
	failureGit(t, project, "apply", "--check", patch)
	if !strings.Contains(string(saved), "new work") || !strings.Contains(string(saved), "+after") {
		t.Fatalf("missing changes: %s", saved)
	}
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Failed || got.Reason != "agent failed" {
		t.Fatalf("task %+v: %v", got, err)
	}
}

func TestFailedWorkMissingBaseInterrupts(t *testing.T) {
	ctx := context.Background()
	db, h, task := openCapTestTask(t)
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = gitws.New()
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	h.complete(task, "project", tasks.Failed, errors.New("agent failed"))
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
	db, h, task := openCapTestTask(t)
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = stubWorkspace{}
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := h.preserveFailedWork(ctx, task, "project", workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.preserveFailedWork(ctx, task, "project", workspace); err != nil {
		t.Fatal(err)
	}
	events, err := db.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(events) != 0 {
		t.Fatalf("events %v: %v", events, err)
	}
}

func TestFailedWorkSweepRetainsWorkspaceOnCaptureFailure(t *testing.T) {
	ctx := context.Background()
	db, h, task := openCapTestTask(t)
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = gitws.New()
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, task.ID, task.AttemptID, tasks.Failed, "failed", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := h.cleanupTerminal(ctx, nil); err == nil {
		t.Fatal("expected cleanup error")
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal(err)
	}
}

func TestFailedWorkRetryDoesNotDuplicateEvent(t *testing.T) {
	ctx := context.Background()
	db, h, task := openCapTestTask(t)
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = stubWorkspace{diff: []byte("patch")}
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.preserveFailedWork(ctx, task, "project", workspace); err != nil {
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
		return errors.New("storage failed")
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestFailedWorkEventFailureInterrupts(t *testing.T) {
	ctx := context.Background()
	db, h, task := openCapTestTask(t)
	h.db = failingPartialEventStore{db}
	h.artifactsDir = filepath.Join(h.stateDir, "artifacts")
	h.ws = stubWorkspace{diff: []byte("patch")}
	workspace := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	h.complete(task, "project", tasks.Failed, errors.New("agent failed"))
	got, err := db.Get(ctx, task.ID)
	if err != nil || got.Status != tasks.Interrupted || !strings.Contains(got.Reason, "agent failed") {
		t.Fatalf("task %+v: %v", got, err)
	}
	if _, err := os.Stat(workspace); err != nil {
		t.Fatal(err)
	}
}

type checkedRemovalWorkspace struct {
	stubWorkspace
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
	db := openTestStore(t)
	rev, err := db.Publish(ctx, "none", []byte(runConfig), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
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
	ws := &checkedRemovalWorkspace{stubWorkspace: stubWorkspace{diff: []byte("patch")}, t: t, db: db, taskID: task.ID}
	h := New(Deps{Store: db, Workspace: ws, StateDir: state, ArtifactsDir: filepath.Join(state, "artifacts"), Specs: testAdapters()})
	if err := os.MkdirAll(filepath.Join(state, "workspaces", task.ID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.cleanupTerminal(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !ws.removed {
		t.Fatal("workspace was not removed")
	}
}
