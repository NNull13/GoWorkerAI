package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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
			ws := &cutWorkspace{Workspace: gitws.New()}
			if tt.cut {
				ws.after = "join"
			}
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
				for _, id := range hubtest.SentChildren(t, db, parent.ID, 2) {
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
				for _, id := range hubtest.SentChildren(t, db, parent.ID, 2) {
					child := hubtest.WaitForStatus(t, db, id, tasks.Succeeded)
					if child.Delivery == nil || !strings.Contains(result.Reason, child.Delivery.Branch) {
						t.Fatalf("child delivery = %+v, reason = %s", child.Delivery, result.Reason)
					}
				}
				return
			}
			hubtest.WaitForStatus(t, db, parent.ID, tasks.AwaitingApproval)
			hubtest.SentChildren(t, db, parent.ID, 2)
			if tt.cut && ws.joins.Load() != 2 {
				t.Fatalf("combine calls = %d, want the initial call and recovery", ws.joins.Load())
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
				hubtest.SentChildren(t, db, parent.ID, 4)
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

// cutWorkspace stops the daemon's work after one of its operations, which took
// effect. A cancellation that nobody asked for is what a stopping daemon leaves.
type cutWorkspace struct {
	*gitws.Workspace
	after string // snapshot, before join, half join or join
	fired atomic.Bool
	joins atomic.Int32
	// spoiled says that a join that failed changed the workspace.
	spoiled atomic.Bool
}

func (w *cutWorkspace) cut(point string) bool {
	return w.after == point && w.fired.CompareAndSwap(false, true)
}

func (w *cutWorkspace) Snapshot(ctx context.Context, project, path, artifacts, base, ref string) (string, error) {
	commit, err := w.Workspace.Snapshot(ctx, project, path, artifacts, base, ref)
	if err == nil && w.cut("snapshot") {
		return "", context.Canceled
	}
	return commit, err
}

func (w *cutWorkspace) Combine(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) error {
	w.joins.Add(1)
	if w.cut("before join") {
		return context.Canceled
	}
	before, err := w.Evidence(ctx, project, path, artifacts, base)
	if err != nil {
		return err
	}
	if err := w.Workspace.Combine(ctx, project, path, artifacts, base, works); err != nil {
		after, readErr := w.Evidence(ctx, project, path, artifacts, base)
		w.spoiled.Store(readErr != nil || string(before) != string(after))
		return err
	}
	if w.cut("half join") {
		// What a kill between two files leaves: one of them is still to come.
		record := filepath.Join(artifacts, "combine")
		state, err := os.ReadFile(record)
		if err != nil {
			return err
		}
		if err := errors.Join(os.Remove(filepath.Join(path, "right.txt")), os.WriteFile(record, []byte(strings.Replace(string(state), "applied", "applying", 1)), 0o600)); err != nil {
			return err
		}
		return context.Canceled
	}
	if w.cut("join") {
		return context.Canceled
	}
	return nil
}

// cutStore stops the daemon's work after a write that took effect.
type cutStore struct {
	storage.Store
	afterBranch int  // the branch admission to cut after, counted from 1
	afterJoin   bool // cut after the step review is recorded
	branches    atomic.Int32
	fired       atomic.Bool
}

func (s *cutStore) Submit(ctx context.Context, revision string, req storage.Request) (tasks.Task, error) {
	task, err := s.Store.Submit(ctx, revision, req)
	if err == nil && req.Branch != nil && int(s.branches.Add(1)) == s.afterBranch {
		return tasks.Task{}, context.Canceled
	}
	return task, err
}

func (s *cutStore) Advance(ctx context.Context, id, attempt string, done storage.StepCompletion, usage ...storage.StepUsage) error {
	err := s.Store.Advance(ctx, id, attempt, done, usage...)
	var evidence workflows.StepEvidence
	if err == nil && s.afterJoin && json.Unmarshal(done.Evidence, &evidence) == nil && evidence.Step == "review" && s.fired.CompareAndSwap(false, true) {
		return context.Canceled
	}
	return err
}

// scripted is an agent step that runs a shell script in its workspace.
func scripted(id, script string) string {
	return fmt.Sprintf(`{"id":%q,"type":"agent","profile":"writer","allow_empty":true,"prompt":%q}`, id, "Do it. <sh>"+script+"</sh>")
}

func branch(name string, steps ...string) string {
	return fmt.Sprintf(`{"name":%q,"steps":[%s]}`, name, strings.Join(steps, ","))
}

func approvalOf(id, step string) string {
	return fmt.Sprintf(`{"id":%q,"type":"approval","of":[%q],"policy":"always"}`, id, step)
}

// parallelRig is a hub on a real repository whose agents run scripts.
type parallelRig struct {
	*hub.Hub
	db     storage.Store
	root   string
	parent tasks.Task
}

func parallelConfig(root, settings string, steps ...string) []byte {
	return fmt.Appendf(nil, `{"apiVersion":"goworker/v1","max_slots":3%s,"projects":{"repo":{"root":%q,"max_parallel":3,"check":{"argv":["true"]}}},
		"profiles":{"writer":{"adapter":"fake","access":"edit"},"reader":{"adapter":"fake","access":"read_only"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[%s]}}}`, settings, root, strings.Join(steps, ","))
}

func startParallelRig(t *testing.T, db storage.Store, ws workspaces.Workspace, settings string, steps ...string) *parallelRig {
	t.Helper()
	r := &parallelRig{db: db, root: hubtest.ParallelRepo(t)}
	for name, content := range map[string]string{"shared.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\n", "old.txt": "one\ntwo\nthree\n", "gone.txt": "bye\n"} {
		if err := os.WriteFile(filepath.Join(r.root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hubtest.RecoveryGit(t, r.root, "add", ".")
	hubtest.RecoveryGit(t, r.root, "commit", "-qm", "files")
	r.Hub = hub.New(hub.Deps{Store: db, Workspace: ws, Specs: hubtest.Adapters(), StateDir: t.TempDir(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.FuncAgent(func(ctx context.Context, s agents.Step, sink func(agents.Event)) (agents.Result, error) {
				_, script, _ := strings.Cut(s.Prompt, "<sh>")
				script, _, _ = strings.Cut(script, "</sh>")
				cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", "exec 2>&1; "+script)
				cmd.Dir, cmd.WaitDelay = s.Workspace, time.Second
				cmd.Env = append(os.Environ(), "PROMPT="+s.Prompt)
				out, err := cmd.Output()
				if err != nil {
					return agents.Result{}, fmt.Errorf("%w: %s", err, out)
				}
				return fake.New(fake.Config{Message: "said " + string(out)}).Run(ctx, s, sink)
			}), nil
		}})
	if _, err := r.Publish(t.Context(), parallelConfig(r.root, settings, steps...), "none", true); err != nil {
		t.Fatal(err)
	}
	r.parent = hubtest.SubmitDemo(t, r.Hub)
	hubtest.StartHub(t, r.Hub)
	return r
}

// approve decides the pending approval of the parent.
func (r *parallelRig) approve(t *testing.T) {
	t.Helper()
	hubtest.WaitForStatus(t, r.db, r.parent.ID, tasks.AwaitingApproval)
	gate := hubtest.SoleApproval(t, r.db)
	if _, err := r.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
}

func (r *parallelRig) git(t *testing.T, args ...string) string {
	t.Helper()
	return hubtest.RecoveryGit(t, r.root, args...)
}

// noSnapshots waits until the project keeps no snapshot.
func (r *parallelRig) noSnapshots(t *testing.T) {
	t.Helper()
	r.waitRefs(t, "refs/goworker/parallel", "")
}

// waitRefs waits until the project has only the refs want under prefix: the end
// of a task is stored before its files go.
func (r *parallelRig) waitRefs(t *testing.T, prefix, want string) {
	t.Helper()
	deadline := time.Now().Add(hubtest.Wait)
	for {
		got := r.git(t, "for-each-ref", "--format=%(refname:short)", prefix)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("refs under %s = %q, want %q", prefix, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestParallelStepSurvivesACutAtEachPoint(t *testing.T) {
	for _, tt := range []struct {
		name        string
		after       string
		afterBranch int
		afterJoin   bool
	}{
		{name: "after the snapshot", after: "snapshot"},
		{name: "between two branches", afterBranch: 1},
		{name: "after the last branch", afterBranch: 3},
		{name: "before the join", after: "before join"},
		{name: "during the join", after: "half join"},
		{name: "after the join", after: "join"},
		{name: "after the step is recorded", afterJoin: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := &cutStore{Store: hubtest.OpenStore(t), afterBranch: tt.afterBranch, afterJoin: tt.afterJoin}
			ws := &cutWorkspace{Workspace: gitws.New(), after: tt.after}
			r := startParallelRig(t, db, ws, "",
				scripted("prepare", "echo seed > seed.txt"), approvalOf("begin", "prepare"),
				fmt.Sprintf(`{"id":"review","type":"parallel","branches":[%s,%s,%s]}`,
					branch("left", scripted("left-edit", "cat seed.txt; echo left > left.txt; { echo left; cat shared.txt; } > all.txt; mv all.txt shared.txt")),
					branch("right", scripted("right-edit", "cat seed.txt; echo right > right.txt; echo right >> shared.txt")),
					branch("look", strings.Replace(scripted("look", "cat seed.txt"), "writer", "reader", 1))),
				approvalOf("gate", "review"))
			r.approve(t)
			hubtest.WaitForEvents(t, db, r.parent.ID, tasks.TasksSent, 1)
			// The approval of the join is the second one.
			deadline := time.Now().Add(hubtest.Wait)
			for r.mustGet(t).Step != 3 || r.mustGet(t).Status != tasks.AwaitingApproval {
				if task := r.mustGet(t); task.Status.Terminal() || time.Now().After(deadline) {
					t.Fatalf("task = %+v", task)
				}
				time.Sleep(5 * time.Millisecond)
			}
			if refs := r.git(t, "for-each-ref", "refs/goworker/parallel"); refs != "" {
				t.Errorf("the snapshot stays after the join: %s", refs)
			}
			cuts, err := db.Events(t.Context(), r.parent.ID, tasks.EventKind(tasks.Ready))
			if err != nil || !slices.ContainsFunc(cuts, func(e tasks.Event) bool { return strings.Contains(string(e.Data), tasks.ReadyDaemonStopped) }) {
				t.Fatalf("the run was not cut: %+v, %v", cuts, err)
			}
			r.approve(t)
			ended := hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Succeeded)
			hubtest.SentChildren(t, db, r.parent.ID, 3)
			hubtest.WaitForEvents(t, db, r.parent.ID, tasks.TasksSent, 1)
			if got := r.git(t, "show", ended.Delivery.Branch+":shared.txt"); got != "left\n1\n2\n3\n4\n5\n6\n7\n8\n9\nright" {
				t.Errorf("shared.txt = %q", got)
			}
			if got := r.git(t, "diff", "--name-only", "HEAD", ended.Delivery.Branch); got != "left.txt\nright.txt\nseed.txt\nshared.txt" {
				t.Errorf("changed files = %q", got)
			}
		})
	}
}

func (r *parallelRig) mustGet(t *testing.T) tasks.Task {
	t.Helper()
	task, err := r.db.Get(t.Context(), r.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestParallelJoinBringsEveryKindOfChange(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	r := startParallelRig(t, db, gitws.New(), "",
		fmt.Sprintf(`{"id":"review","type":"parallel","branches":[%s,%s]}`,
			branch("left", scripted("left-edit", "rm gone.txt; mv old.txt new.txt")),
			branch("right", scripted("right-edit", `printf '\0\1' > data.bin; echo '#!/bin/sh' > run.sh; chmod +x run.sh`))),
		approvalOf("gate", "review"))
	r.approve(t)
	ended := hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Succeeded)
	want := "A\tdata.bin\nD\tgone.txt\nR100\told.txt\tnew.txt\nA\trun.sh"
	if got := r.git(t, "diff", "--name-status", "-M", "HEAD", ended.Delivery.Branch); got != want {
		t.Errorf("changes = %q, want %q", got, want)
	}
	if got := r.git(t, "ls-tree", ended.Delivery.Branch, "run.sh"); !strings.HasPrefix(got, "100755") {
		t.Errorf("run.sh = %q, want it executable", got)
	}
	r.waitRefs(t, "refs/heads/goworker", ended.Delivery.Branch) // the joined ones go
}

func TestParallelConflictKeepsEachWork(t *testing.T) {
	t.Parallel()
	db, ws := hubtest.OpenStore(t), &cutWorkspace{Workspace: gitws.New()}
	r := startParallelRig(t, db, ws, "",
		scripted("prepare", "echo seed > seed.txt"),
		fmt.Sprintf(`{"id":"review","type":"parallel","on_failure":"continue","branches":[%s,%s,%s]}`,
			branch("fine", scripted("fine-edit", "echo fine > fine.txt")),
			branch("left", scripted("left-edit", "for n in 1 2 3 4 5 6 7 8 9 10 11 12; do echo left > c$n; done")),
			branch("right", scripted("right-edit", "for n in 1 2 3 4 5 6 7 8 9 10 11 12; do echo right > c$n; done"))),
		approvalOf("gate", "review"))
	failed := hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "branch_conflict: left and right changed c1, ") || !strings.Contains(failed.Reason, "and 2 more;") {
		t.Errorf("reason = %q", failed.Reason)
	}
	for _, id := range hubtest.SentChildren(t, db, r.parent.ID, 3) {
		child := hubtest.WaitForStatus(t, db, id, tasks.Succeeded)
		name, _ := child.Branch()
		if !strings.Contains(failed.Reason, name+" in "+child.Delivery.Branch) {
			t.Errorf("reason = %q, want it to name %s", failed.Reason, child.Delivery.Branch)
		}
		r.noSnapshots(t) // the workspace is gone, so nothing else is removed
		r.git(t, "rev-parse", "--verify", "refs/heads/"+child.Delivery.Branch)
	}
	if ws.spoiled.Load() {
		t.Error("the join that failed changed the workspace")
	}
}

func TestParallelBranchThatDoesNotSucceed(t *testing.T) {
	for _, tt := range []struct {
		name, policy, script string
		cancel               bool
		want                 tasks.Status
	}{
		{"failed and stop", "stop", "exit 3", false, tasks.Failed},
		{"failed and continue", "continue", "exit 3", false, tasks.Succeeded},
		{"cancelled and stop", "stop", "sleep 60", true, tasks.Failed},
		{"cancelled and continue", "continue", "sleep 60", true, tasks.Succeeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db, ws := hubtest.OpenStore(t), &cutWorkspace{Workspace: gitws.New()}
			r := startParallelRig(t, db, ws, "",
				fmt.Sprintf(`{"id":"review","type":"parallel","on_failure":%q,"branches":[%s,%s]}`, tt.policy,
					branch("left", scripted("left-edit", "echo left > left.txt")), branch("right", scripted("right-edit", tt.script))),
				approvalOf("gate", "review"))
			hubtest.WaitForEvents(t, db, r.parent.ID, tasks.TasksSent, 1)
			right := hubtest.SentChildren(t, db, r.parent.ID, 2)[1]
			if tt.cancel {
				if err := r.Cancel(t.Context(), right); err != nil {
					t.Fatal(err)
				}
			}
			if tt.want == tasks.Succeeded {
				r.approve(t)
			}
			ended := hubtest.WaitForStatus(t, db, r.parent.ID, tt.want)
			if tt.want == tasks.Failed {
				if !strings.Contains(ended.Reason, "sent_task_failed: 1 of 2") || !strings.Contains(ended.Reason, right) || ws.joins.Load() != 0 {
					t.Fatalf("reason = %q after %d joins", ended.Reason, ws.joins.Load())
				}
			} else if got := r.git(t, "show", ended.Delivery.Branch+":left.txt"); got != "left" {
				t.Fatalf("left.txt = %q", got)
			}
			r.noSnapshots(t)
		})
	}
}

// slowCancelStore cancels a task only when its children have ended and the hub
// had time to wake it.
type slowCancelStore struct {
	storage.Store
	t *testing.T
}

func (s slowCancelStore) Cancel(ctx context.Context, id string) error {
	children, err := s.Children(ctx, id)
	if err != nil {
		return err
	}
	for _, child := range children {
		hubtest.WaitForStatus(s.t, s.Store, child, tasks.Cancelled)
	}
	hubtest.AwaitMaintenance()
	return s.Store.Cancel(ctx, id)
}

func TestCancelStopsTheBranchesFirst(t *testing.T) {
	t.Parallel()
	db := slowCancelStore{hubtest.OpenStore(t), t}
	r := startParallelRig(t, db, gitws.New(), "",
		fmt.Sprintf(`{"id":"review","type":"parallel","branches":[%s,%s]}`,
			branch("left", scripted("left-edit", "sleep 60")), branch("right", scripted("right-edit", "sleep 60"))),
		approvalOf("gate", "review"))
	hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Waiting)
	children := hubtest.SentChildren(t, db, r.parent.ID, 2)
	for _, id := range children {
		hubtest.WaitForStatus(t, db, id, tasks.Running)
	}
	if err := r.Cancel(t.Context(), r.parent.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Cancelled) // and never fails because of them
	parentEnd := hubtest.WaitForEvents(t, db, r.parent.ID, tasks.EventKind(tasks.Cancelled), 1)[0]
	for _, id := range children {
		if asked := hubtest.WaitForEvents(t, db, id, tasks.EventKind(tasks.Cancelling), 1)[0]; asked.Seq > parentEnd.Seq {
			t.Errorf("branch %s was asked to stop after its parent ended", id)
		}
		hubtest.WaitForStatus(t, db, id, tasks.Cancelled)
	}
	r.noSnapshots(t)
}

func TestBranchReadsWhatItsParentKnows(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	r := startParallelRig(t, db, gitws.New(), "",
		scripted("prepare", "echo prepared; echo seed > seed.txt; rm -f gone.txt"),
		fmt.Sprintf(`{"id":"review","type":"parallel","branches":[%s,%s]}`,
			branch("left", scripted("left-edit", `printf '%s' "$PROMPT" > left.prompt; cat .git/changes.diff > left.diff`)),
			branch("right",
				`{"id":"route","type":"decision","paths":[{"name":"seeded","rules":[{"field":"files","is":"equals","value":"seed.txt"}],"steps":[`+scripted("right-edit", "echo seeded > route.txt")+`]}],"else":{}}`)),
		`{"id":"gate","type":"approval","of":["review"],"policy":"always","revise":"prepare"}`)
	hubtest.WaitForStatus(t, db, r.parent.ID, tasks.AwaitingApproval)
	gate := hubtest.SoleApproval(t, db)
	if _, err := r.Decide(tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator}), gate.ID, gate.Hash, tasks.RequestChanges, "use fewer words"); err != nil {
		t.Fatal(err)
	}
	hubtest.NextApproval(t, db, gate.ID)
	r.approve(t)
	ended := hubtest.WaitForStatus(t, db, r.parent.ID, tasks.Succeeded)
	hubtest.SentChildren(t, db, r.parent.ID, 4)
	prompt := r.git(t, "show", ended.Delivery.Branch+":left.prompt")
	for _, want := range []string{"said prepared", "use fewer words", workspaces.WorkDiffFile} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt of the branch does not have %q: %s", want, prompt)
		}
	}
	if diff := r.git(t, "show", ended.Delivery.Branch+":left.diff"); !strings.Contains(diff, "+seed") || !strings.Contains(diff, "deleted file mode") {
		t.Errorf("changes that the branch reads = %s", diff)
	}
	if got := r.git(t, "show", ended.Delivery.Branch+":route.txt"); got != "seeded" {
		t.Errorf("route.txt = %q", got)
	}
}

// TestBranchReadsTheWorkThatItsParentStartedWith opens the branches first, before
// any step changes the work of someone else that the task starts with.
func TestBranchReadsTheWorkThatItsParentStartedWith(t *testing.T) {
	t.Parallel()
	h, root := hubtest.IsolationHub(t, "test -f copy; grep -q '^+++ b/copy' .git/changes.diff")
	publishReview(t, h, root)
	db := h.Intake.Store
	active, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	step := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"type":"agent","profile":"agent"}`, id)
	}
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake","access":"read_only"}},
		"workflows":{"demo":{"projects":["repo"],"inputs":{"change":{"type":"string","required":true,"max_bytes":100}},"starts_from":"change",
		"steps":[{"id":"angles","type":"parallel","branches":[%s,%s]},{"id":"gate","type":"approval","of":["angles"],"policy":"always"}]}}}`,
		root, branch("left", step("a")), branch("right", step("b")))
	if _, err := h.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"change":"feature"}`)})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
}

func TestBranchWorkBelongsToItsParent(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	r := startParallelRig(t, db, gitws.New(), `,"rails":{"git":{"integrate":{"into":["landing"]}}}`,
		fmt.Sprintf(`{"id":"review","type":"parallel","branches":[%s,%s]}`,
			branch("left", scripted("left-edit", "echo left > left.txt")), branch("right", scripted("right-edit", "echo right > right.txt"))),
		approvalOf("gate", "review"))
	r.git(t, "branch", "landing")
	hubtest.WaitForStatus(t, db, r.parent.ID, tasks.AwaitingApproval)
	children := hubtest.SentChildren(t, db, r.parent.ID, 2)
	hubtest.AwaitMaintenance()
	r.approve(t)
	hubtest.WaitForEvents(t, db, r.parent.ID, tasks.Delivered, 1)
	if got := r.git(t, "ls-tree", "--name-only", "landing", "left.txt", "right.txt"); got != "left.txt\nright.txt" {
		t.Errorf("delivered files = %q", got)
	}
	list, err := db.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if ready := r.ReadyToDeliver(t.Context(), list, nil); slices.ContainsFunc(ready, func(work delivery.ReadyWork) bool { return slices.Contains(children, work.Task.ID) }) {
		t.Errorf("a branch is ready to deliver: %+v", ready)
	}
	work, err := r.TeamWork(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range work.Work {
		if slices.Contains(children, item.TaskID) {
			t.Errorf("a branch counts as work: %+v", item)
		}
	}
	for _, id := range children {
		child, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if events, err := db.Events(t.Context(), id, tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed); err != nil || len(events) != 0 {
			t.Errorf("deliveries of a branch = %+v, %v", events, err)
		}
		if _, err := r.Deliver(t.Context(), id, client.DeliverTaskRequest{}); !errors.Is(err, storage.ErrConflict) {
			t.Errorf("deliver a branch: %v", err)
		}
		for _, workflow := range []string{child.Workflow, child.WorkflowTitle()} {
			if _, _, err := r.Submit(t.Context(), storage.Request{Workflow: workflow, Project: "repo"}); err == nil || !strings.Contains(err.Error(), "submit its parent workflow") {
				t.Errorf("submit %q: %v", workflow, err)
			}
		}
	}
}

func TestTasksThatBranchesSendCountForTheirParent(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	const send = `{"id":%q,"type":"workflow","workflow":"help","with":{"n":{"value":%q}}}`
	root := hubtest.ParallelRepo(t)
	h := hub.New(hub.Deps{Store: db, Workspace: gitws.New(), Specs: hubtest.Adapters(), StateDir: t.TempDir(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return fake.New(fake.Config{Message: "done"}), nil }})
	config := fmt.Appendf(nil, `{"apiVersion":"goworker/v1","max_slots":3,"projects":{"repo":{"root":%q,"max_parallel":3}},
		"rails":{"budgets":{"children_per_objective":1}},"profiles":{"reader":{"adapter":"fake","access":"read_only"}},
		"workflows":{"help":{"projects":["repo"],"inputs":{"n":{"type":"string","max_bytes":8}},"steps":[{"id":"read","type":"agent","profile":"reader"}]},
		"demo":{"projects":["repo"],"steps":[{"id":"review","type":"parallel","on_failure":"continue","branches":[%s,%s]}]}}}`,
		root, branch("left", fmt.Sprintf(send, "left-send", "1")), branch("right", fmt.Sprintf(send, "right-send", "2")))
	if _, err := h.Publish(t.Context(), config, "none", true); err != nil {
		t.Fatal(err)
	}
	parent := hubtest.SubmitDemo(t, h)
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
	sent, refused := 0, 0
	for _, id := range hubtest.SentChildren(t, db, parent.ID, 2) {
		child, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(child.Reason, "children_per_objective 1 (1 already sent)") {
			refused++
		}
		children, err := db.Children(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		sent += len(children)
	}
	if sent != 1 || refused != 1 {
		t.Errorf("%d tasks sent and %d refused, want one of each", sent, refused)
	}
}
