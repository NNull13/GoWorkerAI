package execution_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestParallelJoinWithGit(t *testing.T) {
	for _, tt := range []struct {
		name, policy                        string
		conflict, fail, revise, cut, cancel bool
	}{
		{name: "merge two editors and repeat after review", revise: true},
		{name: "resume after combine applied", cut: true},
		{name: "cancel concurrent children", cancel: true},
		{name: "preserve conflicting work", policy: `,"on_failure":"continue"`, conflict: true},
		{name: "continue with a failed branch", policy: `,"on_failure":"continue"`, fail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			root := hubtest.ParallelRepo(t)
			config := fmt.Appendf(nil, `{
    "apiVersion":"goworker/v1","max_slots":3,
    "projects":{"repo":{"root":%q,"max_parallel":3}},
    "profiles":{"writer":{"adapter":"fake","access":"edit"}},
    "workflows":{"demo":{"projects":["repo"],"steps":[
     {"id":"prepare","type":"agent","profile":"writer","prompt":"Prepare the seed."},
     {"id":"review","type":"parallel"%s,"branches":[
      {"name":"left","label":"Left editor","steps":[{"id":"left-edit","type":"agent","profile":"writer","from":["prepare"],"allow_empty":true,"prompt":"Left editor."}]},
      {"name":"right","steps":[{"id":"right-edit","type":"agent","profile":"writer","from":["prepare"],"allow_empty":true,"prompt":"Right editor."}]}]},
     {"id":"gate","type":"approval","of":["review"],"revise":"prepare","policy":"always"}]}}}`, root, tt.policy)
			db := hubtest.OpenStore(t)
			ws := &cutAfterCombine{Workspace: gitws.New(), cut: tt.cut}
			entered := make(chan struct{}, 2)
			h := hub.New(hub.Deps{Store: db, Workspace: ws, Specs: hubtest.Adapters(), StateDir: t.TempDir(),
				NewAgent: func(string, agents.Options) (agents.Agent, error) {
					return hubtest.FuncAgent(func(ctx context.Context, s agents.Step, sink func(agents.Event)) (agents.Result, error) {
						name, message, content := "seed.txt", "seed-answer", "uncommitted parent work"
						switch {
						case strings.Contains(s.Prompt, "Left editor."), strings.Contains(s.Prompt, "Right editor."):
							if tt.cancel {
								entered <- struct{}{}
								<-ctx.Done()
								return agents.Result{}, ctx.Err()
							}
							seed, err := os.ReadFile(filepath.Join(s.Workspace, "seed.txt"))
							if err != nil || string(seed) != "uncommitted parent work" || !strings.Contains(s.Prompt, "seed-answer") {
								t.Errorf("branch seed = %q, error = %v; inherited handoff missing = %v", seed, err, !strings.Contains(s.Prompt, "seed-answer"))
								return agents.Result{}, errors.New("branch did not inherit the parent work")
							}
							name, message, content = "left.txt", "left answer", "left"
							if strings.Contains(s.Prompt, "Right editor.") {
								if tt.fail {
									return agents.Result{}, errors.New("right failed")
								}
								name, message, content = "right.txt", "right answer", "right"
							}
							if tt.conflict {
								name = "collision.txt"
							}
						}
						if err := os.WriteFile(filepath.Join(s.Workspace, name), []byte(content), 0o644); err != nil {
							return agents.Result{}, err
						}
						return fake.New(fake.Config{Message: message}).Run(ctx, s, sink)
					}), nil
				}})
			if _, err := h.Publish(ctx, config, "none", true); err != nil {
				t.Fatal(err)
			}
			if err := h.SetStartApproval(ctx, true); err != nil {
				t.Fatal(err)
			}
			parent, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			if tt.cancel {
				hubtest.ReceiveParallel(t, entered)
				hubtest.ReceiveParallel(t, entered)
				hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
				if err := h.Cancel(ctx, parent.ID); err != nil {
					t.Fatal(err)
				}
				for _, id := range sentChildren(t, db, parent.ID, 2) {
					hubtest.WaitForStatus(t, db, id, tasks.Cancelled)
				}
				hubtest.WaitForStatus(t, db, parent.ID, tasks.Cancelled)
				return
			}
			if tt.conflict {
				result := hubtest.WaitForStatus(t, db, parent.ID, tasks.Failed)
				if !strings.Contains(result.Reason, "branch_conflict:") || !strings.Contains(result.Reason, "collision.txt") {
					t.Fatalf("reason = %q", result.Reason)
				}
				for _, id := range sentChildren(t, db, parent.ID, 2) {
					child := hubtest.WaitForStatus(t, db, id, tasks.Succeeded)
					if child.Delivery == nil || !strings.Contains(result.Reason, child.Delivery.Branch) {
						t.Fatalf("child delivery = %+v, reason = %s", child.Delivery, result.Reason)
					}
				}
				return
			}
			hubtest.WaitForStatus(t, db, parent.ID, tasks.AwaitingApproval)
			sentChildren(t, db, parent.ID, 2)
			if tt.cut && ws.calls.Load() != 2 {
				t.Fatalf("combine calls = %d, want the initial call and recovery", ws.calls.Load())
			}
			patch, err := h.TaskDiff(ctx, parent.ID, "")
			if err != nil || !strings.Contains(string(patch.Patch), "left.txt") {
				t.Fatalf("review diff = %+v, %v", patch, err)
			}
			gate := hubtest.SoleApproval(t, db)
			if tt.revise {
				if _, err := h.Decide(ctx, gate.ID, gate.Hash, tasks.RequestChanges, "check again"); err != nil {
					t.Fatal(err)
				}
				hubtest.WaitForStatus(t, db, parent.ID, tasks.AwaitingApproval)
				sentChildren(t, db, parent.ID, 4)
				gate = hubtest.SoleApproval(t, db)
			}
			if _, err := h.Decide(ctx, gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
				t.Fatal(err)
			}
			ended := hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
			if ended.Delivery == nil {
				t.Fatal("merged parent has no branch")
			}
			git := func(file string) string { return hubtest.RecoveryGit(t, root, "show", ended.Delivery.Branch+":"+file) }
			if got := git("left.txt"); got != "left" {
				t.Fatalf("merged left = %q", got)
			}
			if !tt.fail {
				if got := git("right.txt"); got != "right" {
					t.Fatalf("merged right = %q", got)
				}
			}
		})
	}
}

type cutAfterCombine struct {
	*gitws.Workspace
	cut   bool
	calls atomic.Int32
}

func (w *cutAfterCombine) Combine(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) error {
	err := w.Workspace.Combine(ctx, project, path, artifacts, base, works)
	if w.calls.Add(1) == 1 && w.cut && err == nil {
		return context.Canceled
	}
	return err
}
