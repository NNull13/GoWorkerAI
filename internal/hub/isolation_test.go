package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// isolationHub runs script in the workspace as the only agent step of a
// workflow that ends in an approval.
func isolationHub(t *testing.T, script string) (h *Hub, root string) {
	t.Helper()
	root = parallelRepo(t)
	h = New(Deps{Store: openTestStore(t), StateDir: t.TempDir(), Specs: testAdapters(), Workspace: gitws.New(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return funcAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", script)
				cmd.Dir = step.Workspace
				if out, err := cmd.CombinedOutput(); err != nil {
					return agents.Result{}, fmt.Errorf("%w: %s", err, out)
				}
				return agents.Result{}, nil
			}), nil
		},
	})
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent"},{"id":"review","type":"approval","of":["write"]}]}}}`, root)
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	return h, root
}

func approveOnly(t *testing.T, h *Hub, id string) tasks.Task {
	t.Helper()
	waitForStatus(t, h.db, id, tasks.AwaitingApproval)
	item := soleApproval(t, h.db)
	if _, err := h.approve(t.Context(), item.ID, item.Hash, ""); err != nil {
		t.Fatal(err)
	}
	return waitForStatus(t, h.db, id, tasks.Succeeded)
}

func TestAgentGitCommandsDoNotReachTheProject(t *testing.T) {
	h, root := isolationHub(t, `
		git checkout -q -b goworker/t_0001
		for branch in $(git for-each-ref --format='%(refname:short)' refs/heads); do
			[ "$branch" = goworker/t_0001 ] || git branch -D "$branch"
		done
		git branch precious
		echo new > result
		git add result
		git commit -qm "agent commit"`)
	recoveryGit(t, root, "branch", "precious")
	before := recoveryGit(t, root, "for-each-ref")
	task := acceptanceSubmit(t, h)
	startHub(t, h)
	waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
	if got := recoveryGit(t, root, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Errorf("the project lists the workspace:\n%s", got)
	}
	done := approveOnly(t, h, task.ID)
	if done.Delivery == nil || done.Delivery.Branch != "goworker/"+task.ID {
		t.Fatalf("delivery = %+v", done.Delivery)
	}
	if got := recoveryGit(t, root, "log", "--format=%s", "--max-count=2", done.Delivery.Branch); strings.Contains(got, "agent commit") {
		t.Errorf("history has the agent's commit:\n%s", got)
	}
	recoveryGit(t, root, "branch", "-D", done.Delivery.Branch)
	if after := recoveryGit(t, root, "for-each-ref"); after != before {
		t.Errorf("project refs = %q, want %q", after, before)
	}
}

// TestUpgradeFinishesLinkedWorktrees replaces the workspace of a waiting task
// with the linked worktree that an earlier version would have made.
func TestUpgradeFinishesLinkedWorktrees(t *testing.T) {
	h, root := isolationHub(t, "echo new > result")
	task := acceptanceSubmit(t, h)
	startHub(t, h)
	waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
	path := filepath.Join(h.stateDir, "workspaces", task.ID)
	if err := h.removeWorkspace(t.Context(), root, path); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, root, "worktree", "add", "-q", "--detach", path)
	if err := os.WriteFile(filepath.Join(path, "result"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := approveOnly(t, h, task.ID)
	if done.Delivery == nil || recoveryGit(t, root, "show", done.Delivery.Branch+":result") != "new" {
		t.Fatalf("delivery = %+v", done.Delivery)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace remains: %v", err)
	}
	if got := recoveryGit(t, root, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Errorf("worktree remains registered:\n%s", got)
	}
}
