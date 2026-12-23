package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// A process of the previous daemon may still write, so a person decides.
func TestRunHoldsOrphansWhileUncertain(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Claim(ctx); err != nil {
		t.Fatal(err)
	}

	h := New(Deps{StateDir: t.TempDir(), Store: db, Uncertain: true})
	startHub(t, h)

	recovered, err := db.Get(ctx, task.ID)
	if err != nil || recovered.Status != tasks.Interrupted || recovered.Reason != "orphaned_attempt" {
		t.Fatalf("recovered task = %+v, %v", recovered, err)
	}
	if _, err := db.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after recovery = %v, want paused", err)
	}
	if err := h.Run(ctx); err == nil {
		t.Fatal("second Run started another scheduler")
	}
}

func TestParallelRecoveryClosesThreeOrphansBeforeReady(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	roots := map[string]string{"repo": parallelRepo(t), "other": parallelRepo(t)}
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q},"other":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo","other"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`, roots["repo"], roots["other"])
	rev, err := db.Publish(ctx, "none", []byte(config), storage.DispatchLimits{MaxSlots: 3, MaxParallel: map[string]int{"repo": 2}})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(project string) tasks.Task {
		t.Helper()
		task, err := db.Submit(ctx, rev.ID, storage.Request{Project: project, Workflow: "demo", Signature: testSignature})
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := db.Claim(ctx)
		if err != nil || task.ID != claimed.ID {
			t.Fatalf("claim %s: %+v %v", task.ID, claimed, err)
		}
		return claimed
	}
	reviewer := claim("approval")
	deadline := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	if err := db.PauseApproval(ctx, reviewer.ID, reviewer.AttemptID, storage.Gate{
		Hash: testHash("orphan-recovery"), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: deadline,
	}); err != nil {
		t.Fatal(err)
	}
	approval := soleApproval(t, db)
	quota := claim("quota")
	if err := db.PauseTask(ctx, quota.ID, quota.AttemptID, deadline, "paused-session", "provider_limit"); err != nil {
		t.Fatal(err)
	}
	orphans := []tasks.Task{claim("repo"), claim("repo"), claim("other")}
	if err := db.Cancel(ctx, orphans[1].ID); err != nil {
		t.Fatal(err)
	}
	workspace := gitws.New()
	for _, orphan := range orphans {
		worktree := filepath.Join(dir, "workspaces", orphan.ID)
		if _, err := workspace.Ensure(ctx, roots[orphan.Project], worktree, "", ""); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worktree, "retained"), []byte(orphan.AttemptID), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	h := New(Deps{Store: reopened, StateDir: dir, Workspace: workspace, Specs: testAdapters(), Uncertain: true})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.Run(runCtx) }()
	receiveParallel(t, h.Ready())
	stop()
	if err := receiveParallel(t, done); err != nil {
		t.Fatal(err)
	}
	var previous int64
	for _, orphan := range orphans {
		task, err := reopened.Get(ctx, orphan.ID)
		if err != nil || task.Status != tasks.Interrupted || task.AttemptID != "" || task.Reason != "orphaned_attempt" {
			t.Fatalf("recovered task = %+v %v", task, err)
		}
		events, err := reopened.Events(ctx, orphan.ID, tasks.EventKind(tasks.Interrupted))
		if err != nil || len(events) != 1 || events[0].Seq <= previous || !strings.Contains(string(events[0].Data), orphan.AttemptID) {
			t.Fatalf("closure for %s = %+v %v", orphan.ID, events, err)
		}
		previous = events[0].Seq
		worktree := filepath.Join(dir, "workspaces", orphan.ID)
		view, err := h.Recovery(ctx, orphan.ID)
		if err != nil || view.Workspace != worktree || view.ProcessGroup != "unknown" || view.HasChanges == nil || !*view.HasChanges {
			t.Fatalf("recovery view for %s = %+v %v", orphan.ID, view, err)
		}
		if got, err := os.ReadFile(filepath.Join(worktree, "retained")); err != nil || string(got) != orphan.AttemptID {
			t.Fatalf("retained worktree for %s = %q %v", orphan.ID, got, err)
		}
		if err := reopened.Finish(ctx, orphan.ID, orphan.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("stale closure = %v", err)
		}
	}
	saved := soleApproval(t, reopened)
	if saved.ID != approval.ID || saved.Hash != approval.Hash || !saved.Expires.Equal(approval.Expires) {
		t.Fatalf("approval changed: %+v", saved)
	}
	paused, err := reopened.Get(ctx, quota.ID)
	if err != nil || paused.Status != tasks.Paused || paused.SessionID != "paused-session" || !paused.ResumeAt.Equal(deadline) {
		t.Fatalf("quota changed: %+v %v", paused, err)
	}
	if _, err := reopened.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after recovery = %v", err)
	}
	for _, orphan := range orphans {
		if err := h.Resume(ctx); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), orphan.ID) {
			t.Fatalf("resume guard for %s = %v", orphan.ID, err)
		}
		if _, err := h.RecoverAction(ctx, orphan.ID, "retry"); err != nil {
			t.Fatal(err)
		}
	}
	// Verify all slots were released and the pause persisted until guarded resume.
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := reopened.Claim(ctx); err != nil {
			t.Fatalf("claim after reconciliation: %v", err)
		}
	}
}

func TestParallelClaimSkipsQueuedRetiringID(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	submit := func(project string) tasks.Task {
		t.Helper()
		task, err := db.Submit(ctx, revision.ID, storage.Request{Project: project, Workflow: "demo", Signature: testSignature})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	excluded, eligible := submit("repo"), submit("other")
	claimed, err := db.Claim(ctx, excluded.ID)
	if err != nil || claimed.ID != eligible.ID {
		t.Fatalf("claim with exclusion = %+v, %v", claimed, err)
	}
	claimed, err = db.Claim(ctx)
	if err != nil || claimed.ID != excluded.ID {
		t.Fatalf("claim after clearing exclusion = %+v, %v", claimed, err)
	}
}

// A task whose daemon was killed goes on at its step, and its agent learns
// that the workspace may hold part of the work.
func TestRunGoesOnWithOrphans(t *testing.T) {
	db := openTestStore(t)
	prompts := make(chan string, 1)
	h := New(Deps{
		StateDir: t.TempDir(), Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, Specs: testAdapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			return funcAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				if name == agents.Fake {
					prompts <- step.Prompt
				}
				return agents.Result{Message: "done", Output: "done"}, nil
			}), nil
		},
	})
	if _, err := h.Publish(t.Context(), []byte(strings.Replace(runConfig, `{"adapter":"fake"}`, `{"adapter":"fake","access":"edit"}`, 1)), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Claim(t.Context()); err != nil {
		t.Fatal(err)
	}
	startHub(t, h)

	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	if prompt := receiveParallel(t, prompts); !strings.HasPrefix(prompt, cutPreamble) {
		t.Errorf("prompt = %q, want it to say that the step was cut", prompt)
	}
}

// The approved work was checked before a step that the stop cut, and that step
// may have changed it: the task goes on instead of failing the approval check.
func TestStopDuringAStepAfterAnApproval(t *testing.T) {
	db := openTestStore(t)
	ws := &acceptanceWorkspace{diff: []byte("approved")}
	cut := make(chan struct{})
	var runs atomic.Int32
	newHub := func() *Hub {
		return New(Deps{
			StateDir: t.TempDir(), Store: db, Workspace: ws, Specs: testAdapters(),
			NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
				return funcAgent(func(ctx context.Context, _ agents.Step, _ func(agents.Event)) (agents.Result, error) {
					if name == agents.Fake && runs.Add(1) == 2 {
						ws.mu.Lock()
						ws.diff = []byte("half of the step after")
						ws.mu.Unlock()
						close(cut)
						<-ctx.Done()
						return agents.Result{}, ctx.Err()
					}
					return agents.Result{Message: "done", Output: "done"}, nil
				}), nil
			},
		})
	}
	h := newHub()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	config := strings.Replace(runConfig, `"of":["implement","verify"]}`, `"of":["implement","verify"]},{"id":"polish","type":"agent","profile":"agent"}`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task := acceptanceSubmit(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	receiveParallel(t, cut)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	startHub(t, newHub())
	waitForStatus(t, db, task.ID, tasks.Succeeded)
	if got := runs.Load(); got != 3 {
		t.Errorf("agent runs = %d, want 3: only the cut step runs again", got)
	}
}

// killedWorkspace is a workspace whose git is killed by the stop: the error
// it returns does not wrap the cancellation.
type killedWorkspace struct {
	stubWorkspace
	capturing chan struct{}
}

func (w killedWorkspace) Evidence(ctx context.Context, _, _, _, _ string) ([]byte, error) {
	w.capturing <- struct{}{}
	<-ctx.Done()
	return nil, errors.New("git diff: signal: terminated")
}

// A stop that kills the git of the evidence capture does not fail the task:
// it goes on at the same step.
func TestStopDuringEvidenceCaptureReadiesTask(t *testing.T) {
	db := openTestStore(t)
	capturing := make(chan struct{}, 1)
	h := New(Deps{
		StateDir: t.TempDir(), Store: db, Workspace: killedWorkspace{capturing: capturing}, Specs: testAdapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return funcAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
				return agents.Result{Message: "done", Output: "done"}, nil
			}), nil
		},
	})
	if _, err := h.Publish(t.Context(), []byte(runConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	receiveParallel(t, capturing)
	stop()
	if err = receiveParallel(t, done); err != nil {
		t.Fatal(err)
	}
	got, err := db.Get(t.Context(), task.ID)
	if err != nil || got.Status != tasks.Ready || got.Step != 0 {
		t.Fatalf("task after the stop = %+v, %v; want ready at step 0", got, err)
	}
}

// gateWorkspace stops at the third look at the workspace, which is the one of
// the approval, until the stop.
type gateWorkspace struct {
	deliveryWorkspace
	looks  atomic.Int32
	atGate chan struct{}
}

func (w *gateWorkspace) Evidence(ctx context.Context, _, _, _, _ string) ([]byte, error) {
	if w.looks.Add(1) == 3 {
		close(w.atGate)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []byte("approved"), nil
}

// The step after an approval was not cut when the stop came at the approval.
func TestStopAtAnApprovalDoesNotCutTheNextStep(t *testing.T) {
	db := openTestStore(t)
	ws := &gateWorkspace{atGate: make(chan struct{})}
	prompts := make(chan string, 8)
	newHub := func() *Hub {
		return New(Deps{
			StateDir: t.TempDir(), Store: db, Workspace: ws, Specs: testAdapters(),
			NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
				return funcAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
					if name == agents.Fake {
						prompts <- step.Prompt
					}
					return agents.Result{Message: "done", Output: "done"}, nil
				}), nil
			},
		})
	}
	h := newHub()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	config := strings.Replace(runConfig, `"of":["implement","verify"]}`, `"of":["implement","verify"]},{"id":"polish","type":"agent","profile":"agent"}`, 1)
	config = strings.Replace(config, `{"adapter":"fake"}`, `{"adapter":"fake","access":"edit"}`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task := acceptanceSubmit(t, h)
	receiveParallel(t, ws.atGate)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	startHub(t, newHub())
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.Succeeded)
	var last string
	for len(prompts) > 0 {
		last = <-prompts
	}
	if strings.Contains(last, cutPreamble) {
		t.Errorf("the step after the approval was told that it was cut: %q", last)
	}
}

// The usage of the cut run is counted once, and the run that goes on adds its
// own.
func TestStopCountsTheUsageOfTheCutRunOnce(t *testing.T) {
	db := openTestStore(t)
	cut := make(chan struct{})
	var runs atomic.Int32
	newHub := func() *Hub {
		return New(Deps{
			StateDir: t.TempDir(), Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, Specs: testAdapters(),
			NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
				return funcAgent(func(ctx context.Context, _ agents.Step, sink func(agents.Event)) (agents.Result, error) {
					if name != agents.Fake {
						return agents.Result{Message: "done", Output: "done"}, nil
					}
					sink(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 10, TokensOut: 5}})
					if runs.Add(1) == 1 {
						close(cut)
						<-ctx.Done()
						return agents.Result{}, ctx.Err()
					}
					return agents.Result{Message: "done", Output: "done"}, nil
				}), nil
			},
		})
	}
	h := newHub()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if _, err := h.Publish(t.Context(), []byte(runConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task := acceptanceSubmit(t, h)
	receiveParallel(t, cut)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	steps, err := db.TaskSteps(t.Context(), task.ID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("usage after the stop = %+v, %v; want the cut run once", steps, err)
	}
	startHub(t, newHub())
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	if steps, err = db.TaskSteps(t.Context(), task.ID); err != nil || len(steps) != 2 {
		t.Errorf("usage after the run that went on = %+v, %v; want two runs", steps, err)
	}
}

// A task whose end was not stored keeps its workspace, so the daemon that goes
// on with it delivers the work instead of finding no changes.
func TestWorkIsKeptUntilTheEndIsStored(t *testing.T) {
	db, root, state := openTestStore(t), parallelRepo(t), t.TempDir()
	newHub := func(store storage.Store) *Hub {
		return New(Deps{Store: store, StateDir: state, Specs: testAdapters(), Workspace: gitws.New(), NewAgent: writerFactory(nil)})
	}
	store := &fullStore{Store: db, full: -1, tried: make(chan struct{}, 8)}
	h := newHub(store)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if _, err := h.Publish(t.Context(), []byte(writerConfig(root, 1)), "none", false); err != nil {
		t.Fatal(err)
	}
	task := acceptanceSubmit(t, h)
	receiveParallel(t, store.tried)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	startHub(t, newHub(db))
	ended := waitForStatus(t, db, task.ID, tasks.Succeeded)
	if ended.Delivery == nil || ended.Delivery.Branch != "goworker/"+task.ID || recoveryGit(t, root, "show", ended.Delivery.Branch+":result") != "new" {
		t.Fatalf("delivery = %+v, reason %q", ended.Delivery, ended.Reason)
	}
	waitForNoFile(t, filepath.Join(state, "workspaces", task.ID))
}

// The work of the earlier steps was in the workspace: without it the next ones
// must not run on a fresh copy as if nothing had happened.
func TestTaskFailsWhenItsWorkspaceIsGone(t *testing.T) {
	db, root, state := openTestStore(t), parallelRepo(t), t.TempDir()
	second := make(chan struct{})
	newHub := func() *Hub {
		return New(Deps{Store: db, StateDir: state, Specs: testAdapters(), Workspace: gitws.New(), NewAgent: writerFactory(second)})
	}
	h := newHub()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if _, err := h.Publish(t.Context(), []byte(writerConfig(root, 2)), "none", false); err != nil {
		t.Fatal(err)
	}
	task := acceptanceSubmit(t, h)
	receiveParallel(t, second)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(state, "workspaces", task.ID)); err != nil {
		t.Fatal(err)
	}
	startHub(t, newHub())
	if failed := waitForStatus(t, db, task.ID, tasks.Failed); failed.Reason != errWorkspaceGone.Error() {
		t.Fatalf("reason = %q", failed.Reason)
	}
}

// writerConfig has steps agent steps in the repository at root.
func writerConfig(root string, steps int) string {
	list := make([]string, steps)
	for i := range list {
		list[i] = fmt.Sprintf(`{"id":"write-%d","type":"agent","profile":"agent"}`, i+1)
	}
	return fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[%s]}}}`,
		root, strings.Join(list, ","))
}

// writerFactory makes agents that write a result. With second, the second run
// closes it and lasts until the stop.
func writerFactory(second chan struct{}) func(string, agents.Options) (agents.Agent, error) {
	var runs atomic.Int32
	return func(string, agents.Options) (agents.Agent, error) {
		return funcAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
			if runs.Add(1) == 2 && second != nil {
				close(second)
				<-ctx.Done()
				return agents.Result{}, ctx.Err()
			}
			return agents.Result{}, os.WriteFile(filepath.Join(step.Workspace, "result"), []byte("new"), 0o600)
		}), nil
	}
}
