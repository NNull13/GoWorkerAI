package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// publishReview gives the project a branch with work and a workflow that reads it.
func publishReview(t *testing.T, h *Hub, root string) {
	t.Helper()
	main := recoveryGit(t, root, "branch", "--show-current")
	recoveryGit(t, root, "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(root, "copy"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, root, "add", "copy")
	recoveryGit(t, root, "commit", "-qm", "copy")
	recoveryGit(t, root, "checkout", "-q", main)
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake","access":"read_only"}},
		"workflows":{"demo":{"projects":["repo"],"inputs":{"change":{"type":"string","required":true,"max_bytes":100}},"starts_from":"change",
		"steps":[{"id":"read","type":"agent","profile":"agent"},{"id":"review","type":"approval","of":["read"]}]}}}`, root)
	active, err := h.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestReviewStartsWithTheChangesOfABranch(t *testing.T) {
	h, root := isolationHub(t, "test -f copy; grep -q '^+++ b/copy' .git/changes.diff")
	publishReview(t, h, root)
	startHub(t, h)
	submit := func(branch string) tasks.Task {
		t.Helper()
		task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(fmt.Sprintf(`{"change":%q}`, branch))})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}

	task := submit("feature")
	waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
	workspace, artifacts := h.files.Workspace(task.ID), h.files.TaskArtifacts(task.ID)
	base, err := h.ws.Base(t.Context(), root, workspace, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	if diff, err := h.ws.Evidence(t.Context(), root, workspace, artifacts, base); err != nil || !strings.Contains(string(diff), "b/copy") {
		t.Errorf("the approval does not show the changes: %v\n%s", err, diff)
	}
	if done := approveOnly(t, h, task.ID); done.Delivery != nil {
		t.Errorf("a review that changed nothing delivered %s", done.Delivery.Branch)
	}

	failed := waitForStatus(t, h.db, submit("missing").ID, tasks.Failed)
	if !strings.Contains(failed.Reason, "no branch missing") {
		t.Errorf("reason = %q", failed.Reason)
	}
	if _, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", BaseTaskID: task.ID, Inputs: json.RawMessage(`{"change":"feature"}`)}); err == nil {
		t.Error("the task starts from a branch and from another task")
	}
}

// What a review started with is not work of the task, so a failure does not save it.
func TestFailedReviewSavesNothing(t *testing.T) {
	h, root := isolationHub(t, "exit 1")
	publishReview(t, h, root)
	startHub(t, h)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"change":"feature"}`)})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, h.db, task.ID, tasks.Failed)
	if branches := recoveryGit(t, root, "branch", "--list", "goworker/*"); branches != "" {
		t.Errorf("saved branches: %s", branches)
	}
}
