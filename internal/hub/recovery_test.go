package hub

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func recoveryGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func recoveryFixture(t *testing.T) (*Hub, tasks.Task, string, string) {
	t.Helper()
	ctx := t.Context()
	project, state := t.TempDir(), t.TempDir()
	recoveryGit(t, project, "init", "-q")
	recoveryGit(t, project, "config", "user.name", "Recovery Test")
	recoveryGit(t, project, "config", "user.email", "recovery@example.test")
	if err := os.WriteFile(filepath.Join(project, "original"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, project, "add", ".")
	recoveryGit(t, project, "commit", "-qm", "initial")
	db := openTestStore(t)
	h := New(Deps{Store: db, Workspace: gitws.New(), StateDir: state, Specs: testAdapters()})
	config := strings.Replace(runConfig, `"/repo"`, string(mustJSON(t, project)), 1)
	rev, err := h.Publish(ctx, []byte(config), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"issue":"recover"}`), Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "workspaces", task.ID)
	if _, err := h.ws.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	artifacts := filepath.Join(state, "artifacts", task.ID)
	if _, err := h.ws.Base(ctx, project, path, artifacts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "changed"), []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	return h, task, project, path
}

func mustJSON(t *testing.T, value string) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRecoveryActions(t *testing.T) {
	for _, action := range []string{"discard", "keep", "retry"} {
		t.Run(action, func(t *testing.T) {
			h, task, project, path := recoveryFixture(t)
			ctx := t.Context()
			for range 22 {
				if err := h.db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.ArtifactPruned, Data: json.RawMessage(`{}`)}); err != nil {
					t.Fatal(err)
				}
			}
			view, err := h.Recovery(ctx, task.ID)
			if err != nil || view.Workspace != path || view.HasChanges == nil || !*view.HasChanges || view.ProcessGroup != "unknown" || len(view.Events) != 20 || len(view.Actions) != 3 {
				t.Fatalf("view = %+v, %v", view, err)
			}
			if err := h.Resume(ctx); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), task.ID) {
				t.Fatalf("resume = %v", err)
			}
			result, err := h.RecoverAction(ctx, task.ID, action)
			if err != nil {
				t.Fatal(err)
			}
			if action == "retry" {
				replacement := result.Task
				if replacement.ID == task.ID || replacement.Status != tasks.Queued || replacement.Workflow != task.Workflow || replacement.Project != task.Project || string(replacement.Inputs) != string(task.Inputs) {
					t.Fatalf("replacement = %+v", replacement)
				}
				events, err := h.db.Events(ctx, replacement.ID)
				if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), "recovery/"+task.ID) {
					t.Fatalf("retry source = %+v, %v", events, err)
				}
				if patch, err := os.ReadFile(filepath.Join(h.files.Artifacts, task.ID, statedir.PartialWork)); err != nil || !strings.Contains(string(patch), "+retained") {
					t.Fatalf("partial work = %q, %v", patch, err)
				}
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace still present: %v", err)
			}
			if refs := recoveryGit(t, project, "for-each-ref", "refs/goworker"); refs != "" {
				t.Fatalf("project keeps %s", refs)
			}
			if action != "retry" {
				if action == "keep" && recoveryGit(t, project, "show", "goworker/"+task.ID+"-recovered:changed") != "retained" {
					t.Fatal("recovered content missing")
				}
				if action == "keep" && (result.Branch != "goworker/"+task.ID+"-recovered" || result.Commit == "") {
					t.Fatalf("keep result = %+v", result)
				}
			}
			events, err := h.db.Events(ctx, task.ID)
			wantEvent := map[string]tasks.EventKind{"discard": "recovery_discarded", "keep": "recovery_kept", "retry": "recovery_retried"}[action]
			if err != nil || len(events) < 3 {
				t.Fatalf("events = %+v, %v", events, err)
			}
			decision, reconciled, handled := events[len(events)-3], events[len(events)-2], events[len(events)-1]
			if decision.Kind != wantEvent || reconciled.Kind != "reconciled" || handled.Kind != tasks.TaskHandled {
				t.Fatalf("last events = %s, %s, %s", decision.Kind, reconciled.Kind, handled.Kind)
			}
			if action == "keep" && (!strings.Contains(string(decision.Data), result.Branch) || !strings.Contains(string(decision.Data), result.Commit)) {
				t.Fatalf("missing delivery details: %s", events[len(events)-2].Data)
			}
			if _, err := h.RecoverAction(ctx, task.ID, action); !errors.Is(err, storage.ErrConflict) {
				t.Fatalf("repeated action = %v", err)
			}
			if err := h.Resume(ctx); err != nil {
				t.Fatalf("resume reconciled: %v", err)
			}
		})
	}
}

// A daemon can stop between a retry and the removal of the old workspace, or
// while it creates one.
func TestStartRemovesTheWorkspacesOfRetriedTasks(t *testing.T) {
	for _, tt := range []struct {
		name  string
		retry bool
		// halfway leaves the workspace as if it was never completed.
		halfway bool
	}{{"retried", true, false}, {"retried while it was created", true, true}, {"not recovered yet", false, false}} {
		t.Run(tt.name, func(t *testing.T) {
			h, task, project, path := recoveryFixture(t)
			left := path
			if tt.halfway {
				left = path + ".new"
				if err := os.Rename(path, left); err != nil {
					t.Fatal(err)
				}
			}
			if tt.retry {
				if _, err := h.db.Reconcile(t.Context(), task.ID, "retry", nil); err != nil {
					t.Fatal(err)
				}
			}
			startHub(t, h)
			_, err := os.Stat(left)
			if gone := errors.Is(err, os.ErrNotExist); gone != tt.retry {
				t.Errorf("workspace is gone = %t, want %t", gone, tt.retry)
			}
			if refs := recoveryGit(t, project, "for-each-ref", "refs/goworker"); (refs == "") != tt.retry {
				t.Errorf("project refs = %q", refs)
			}
		})
	}
}

func TestRecoveryForceAndRefusal(t *testing.T) {
	h, task, _, _ := recoveryFixture(t)
	if err := h.ResumeRecovery(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	events, err := h.db.EventsAfter(t.Context(), 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == "resume_forced" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing resume_forced event")
	}
	if _, err := h.RecoverAction(t.Context(), task.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	replacement, err := h.db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"discard", "keep", "retry"} {
		if _, err := h.RecoverAction(t.Context(), replacement.ID, action); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("%s non-interrupted: %v", action, err)
		}
	}
	if _, err := h.Recovery(t.Context(), replacement.ID); !errors.Is(err, storage.ErrConflict) || err.Error() != "task "+replacement.ID+" is not interrupted" {
		t.Fatalf("show non-interrupted: %v", err)
	}
}

func TestRecoveryShowsDamagedWorkspace(t *testing.T) {
	h, task, project, path := recoveryFixture(t)
	// The files count, not the repository that the agent could reach.
	if err := os.RemoveAll(filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	if view, err := h.Recovery(t.Context(), task.ID); err != nil || view.HasChanges == nil || !*view.HasChanges {
		t.Fatalf("workspace without a repository = %+v, %v", view, err)
	}
	if err := os.Rename(filepath.Join(project, ".git"), filepath.Join(project, "moved")); err != nil {
		t.Fatal(err)
	}
	view, err := h.Recovery(t.Context(), task.ID)
	if err != nil || view.Workspace != path || view.HasChanges != nil || view.ChangesError == "" || len(view.Events) == 0 {
		t.Fatalf("damaged workspace view = %+v, %v", view, err)
	}
}
