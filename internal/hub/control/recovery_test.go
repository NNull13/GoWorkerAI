package control_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// recoveryFixture has an interrupted task whose workspace has a change.
func recoveryFixture(t *testing.T) (*hub.Hub, tasks.Task, string, string) {
	t.Helper()
	h, task, project, path := runningFixture(t)
	if err := h.Intake.Store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	return h, task, project, path
}

// runningFixture is recoveryFixture as a killed daemon leaves it.
func runningFixture(t *testing.T) (*hub.Hub, tasks.Task, string, string) {
	t.Helper()
	ctx := t.Context()
	project, state := t.TempDir(), t.TempDir()
	hubtest.RecoveryGit(t, project, "init", "-q")
	hubtest.RecoveryGit(t, project, "config", "user.name", "Recovery Test")
	hubtest.RecoveryGit(t, project, "config", "user.email", "recovery@example.test")
	if err := os.WriteFile(filepath.Join(project, "original"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	hubtest.RecoveryGit(t, project, "add", ".")
	hubtest.RecoveryGit(t, project, "commit", "-qm", "initial")
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Workspace: gitws.New(), StateDir: state, Specs: hubtest.Adapters()})
	config := strings.Replace(hubtest.RunConfig, `"/repo"`, string(hubtest.MustJSON(t, project)), 1)
	rev, err := h.Publish(ctx, []byte(config), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"issue":"recover"}`), Signature: hubtest.Signature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "workspaces", task.ID)
	if _, err := h.Deliverer.Workspaces.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	artifacts := filepath.Join(state, "artifacts", task.ID)
	if _, err := h.Deliverer.Workspaces.Base(ctx, project, path, artifacts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "changed"), []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	return h, task, project, path
}

func TestRecoveryActions(t *testing.T) {
	for _, action := range []string{"discard", "keep", "retry"} {
		t.Run(action, func(t *testing.T) {
			h, task, project, path := recoveryFixture(t)
			ctx := t.Context()
			for range 22 {
				if err := h.Intake.Store.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.ArtifactPruned, Data: json.RawMessage(`{}`)}); err != nil {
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
				events, err := h.Intake.Store.Events(ctx, replacement.ID)
				if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), "recovery/"+task.ID) {
					t.Fatalf("retry source = %+v, %v", events, err)
				}
				if patch, err := os.ReadFile(filepath.Join(h.Deliverer.Files.Artifacts, task.ID, statedir.PartialWork)); err != nil || !strings.Contains(string(patch), "+retained") {
					t.Fatalf("partial work = %q, %v", patch, err)
				}
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace still present: %v", err)
			}
			if refs := hubtest.RecoveryGit(t, project, "for-each-ref", "refs/goworker"); refs != "" {
				t.Fatalf("project keeps %s", refs)
			}
			if action != "retry" {
				if action == "keep" && hubtest.RecoveryGit(t, project, "show", "goworker/"+task.ID+"-recovered:changed") != "retained" {
					t.Fatal("recovered content missing")
				}
				if action == "keep" && (result.Branch != "goworker/"+task.ID+"-recovered" || result.Commit == "") {
					t.Fatalf("keep result = %+v", result)
				}
			}
			events, err := h.Intake.Store.Events(ctx, task.ID)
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

// A retry that cannot save the only copy of the work must not hide the task.
func TestRetryOfRetainedWorkNeedsItSaved(t *testing.T) {
	h, task, project, path := runningFixture(t)
	ctx := t.Context()
	db := h.Intake.Store
	if err := db.Interrupt(ctx, task.ID, task.AttemptID, "unable to save partial work", tasks.Delivery{}, storage.HoldTask); err != nil {
		t.Fatal(err)
	}
	// Without the repository of the project, nothing can be captured.
	repository, moved := filepath.Join(project, ".git"), filepath.Join(project, "moved")
	if err := os.Rename(repository, moved); err != nil {
		t.Fatal(err)
	}
	// The second id names the same task.
	for _, id := range []string{task.ID, "t_1"} {
		if _, err := h.RecoverAction(ctx, id, "retry"); !errors.Is(err, delivery.ErrWorkNotSaved) || !strings.Contains(err.Error(), "Nothing was lost") {
			t.Fatalf("retry without a saved copy = %v", err)
		}
		status, err := db.HubStatus(ctx)
		if err != nil || !slices.Equal(status.Retained, []string{task.ID}) || status.Queued != 0 {
			t.Fatalf("hub status = %+v, %v", status, err)
		}
		if _, err := os.Stat(filepath.Join(path, "changed")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(moved, repository); err != nil {
		t.Fatal(err)
	}
	result, err := h.RecoverAction(ctx, task.ID, "retry")
	if err != nil || result.Task.Status != tasks.Queued {
		t.Fatalf("retry = %+v, %v", result, err)
	}
	if patch, err := os.ReadFile(filepath.Join(h.Deliverer.Files.Artifacts, task.ID, statedir.PartialWork)); err != nil || !strings.Contains(string(patch), "+retained") {
		t.Fatalf("partial work = %q, %v", patch, err)
	}
	if status, err := db.HubStatus(ctx); err != nil || len(status.Retained) != 0 {
		t.Fatalf("hub status after the retry = %+v, %v", status, err)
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
				if _, err := h.Intake.Store.Reconcile(t.Context(), task.ID, "retry", nil); err != nil {
					t.Fatal(err)
				}
			}
			hubtest.StartHub(t, h)
			_, err := os.Stat(left)
			if gone := errors.Is(err, os.ErrNotExist); gone != tt.retry {
				t.Errorf("workspace is gone = %t, want %t", gone, tt.retry)
			}
			if refs := hubtest.RecoveryGit(t, project, "for-each-ref", "refs/goworker"); (refs == "") != tt.retry {
				t.Errorf("project refs = %q", refs)
			}
		})
	}
}

// A daemon can die while it creates the workspace of a task that a person cancels.
func TestStartRemovesTheWorkspacesOfCancelledTasks(t *testing.T) {
	for _, tt := range []struct{ name, suffix string }{{"created", ""}, {"while it was created", ".new"}} {
		t.Run(tt.name, func(t *testing.T) {
			h, task, project, path := runningFixture(t)
			if tt.suffix != "" {
				if err := os.Rename(path, path+tt.suffix); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.Cancel(t.Context(), task.ID); err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Cancelled)
			hubtest.AwaitMaintenance()
			if _, err := os.Stat(path + tt.suffix); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the workspace is still there: %v", err)
			}
			if refs := hubtest.RecoveryGit(t, project, "for-each-ref", "refs/goworker"); refs != "" {
				t.Errorf("project refs = %q", refs)
			}
		})
	}
}

// Git leaves its lock when it is stopped with the daemon at a bad moment.
func TestATaskGoesOnAfterAStoppedGit(t *testing.T) {
	h, task, project, path := runningFixture(t)
	ref := hubtest.RecoveryGit(t, project, "for-each-ref", "--format=%(refname)", "refs/goworker")
	if err := h.Deliverer.Workspaces.Remove(t.Context(), project, path); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(project, ".git", ref+".lock")
	if err := errors.Join(os.MkdirAll(filepath.Dir(lock), 0o700), os.WriteFile(lock, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Deliverer.Workspaces.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Errorf("the workspace of %s cannot be created again: %v", task.ID, err)
	}
}

func TestRecoveryForceAndRefusal(t *testing.T) {
	h, task, _, _ := recoveryFixture(t)
	if err := h.ResumeRecovery(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	events, err := h.Intake.Store.EventsAfter(t.Context(), 0, 100, "")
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
	replacement, err := h.Intake.Store.Claim(t.Context())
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
