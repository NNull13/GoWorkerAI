package hubtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

const RunConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"agent"},
		{"id":"verify","type":"check"},
		{"id":"review","type":"approval","of":["implement","verify"]}
	]}},
	"approvals":{"timeout":"1h"}
}`

type DeliveryWorkspace struct{ StubWorkspace }

func (DeliveryWorkspace) Deliver(_ context.Context, _, _, _, base, branch, _ string) (name, commit string, err error) {
	if base != "0123abc" || !strings.HasPrefix(branch, "goworker/") {
		return "", "", fmt.Errorf("unexpected delivery base %q or branch %q", base, branch)
	}
	return branch, "delivered-commit", nil
}

type MemoWorkspace struct{ StubWorkspace }

func (MemoWorkspace) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	return "", "", workspaces.ErrNoChanges
}

type AcceptanceWorkspace struct {
	DeliveryWorkspace
	Mu        sync.RWMutex
	Diff      []byte
	Delivered map[string]bool
}

// Rules are the instructions of every project.
func (*AcceptanceWorkspace) Rules(context.Context, string, string, ...string) (string, error) {
	return "use tabs", nil
}

func (w *AcceptanceWorkspace) Evidence(context.Context, string, string, string, string) ([]byte, error) {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return append([]byte(nil), w.Diff...), nil
}

func (w *AcceptanceWorkspace) Deliver(ctx context.Context, root, workspace, artifacts, base, branch, message string) (name, commit string, err error) {
	name, commit, err = w.DeliveryWorkspace.Deliver(ctx, root, workspace, artifacts, base, branch, message)
	if err == nil {
		w.Mu.Lock()
		if w.Delivered == nil {
			w.Delivered = make(map[string]bool)
		}
		w.Delivered[name] = true
		w.Mu.Unlock()
	}
	return name, commit, err
}

func AcceptanceSubmit(t *testing.T, h *hub.Hub) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// IsolationHub runs script in the workspace as the only agent step of a
// workflow that ends in an approval.
func IsolationHub(t *testing.T, script string) (h *hub.Hub, root string) {
	t.Helper()
	root = ParallelRepo(t)
	h = hub.New(hub.Deps{Store: OpenStore(t), StateDir: t.TempDir(), Specs: Adapters(), Workspace: gitws.New(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return FuncAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", script)
				cmd.Dir = step.Workspace
				cmd.Env = append(os.Environ(), "RULES="+step.Rules)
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

func ApproveOnly(t *testing.T, h *hub.Hub, id string) tasks.Task {
	t.Helper()
	WaitForStatus(t, h.Intake.Store, id, tasks.AwaitingApproval)
	item := SoleApproval(t, h.Intake.Store)
	if _, err := h.Approve(t.Context(), item.ID, item.Hash, ""); err != nil {
		t.Fatal(err)
	}
	return WaitForStatus(t, h.Intake.Store, id, tasks.Succeeded)
}

func FailureGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func RecoveryGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func MustJSON(t *testing.T, value string) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func PatchOf(name string, added ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n-old\n", name, name, name, name, len(added))
	for _, line := range added {
		b.WriteString("+" + line + "\n")
	}
	return b.String()
}
