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
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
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

func parallelRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	recoveryGit(t, root, "init", "-q")
	recoveryGit(t, root, "config", "user.name", "Parallel Test")
	recoveryGit(t, root, "config", "user.email", "parallel@example.test")
	recoveryGit(t, root, "commit", "--allow-empty", "-qm", "initial")
	return root
}

func receiveParallel[T any](t *testing.T, ch <-chan T) (value T) {
	t.Helper()
	select {
	case value = <-ch:
	case <-time.After(testWait):
		t.Fatal("timed out waiting for worker")
	}
	return value
}

type parallelInvocation struct {
	step    agents.Step
	release chan struct{}
}

type parallelRunner struct {
	task      tasks.Task
	entered   chan<- struct{}
	cancelled chan<- struct{}
	drain     <-chan struct{}
	closed    chan<- tasks.Task
}

func (r parallelRunner) Run(ctx context.Context, id string, _ workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	if id != r.task.ID {
		return nil, false, errors.New("wrong task broker")
	}
	if string(input) == `{"hold":true}` {
		r.entered <- struct{}{}
		<-ctx.Done()
		r.cancelled <- struct{}{}
		<-r.drain
		return nil, false, ctx.Err()
	}
	result, err := json.Marshal(r.task.AttemptID)
	return result, false, err
}

func (r parallelRunner) Close(id string) {
	if id == r.task.ID {
		r.closed <- r.task
	}
}

func TestParallelWorkersIsolateAttemptsAndDeliverSameRepository(t *testing.T) {
	ctx := t.Context()
	db, state := openTestStore(t), t.TempDir()
	repo, other := parallelRepo(t), parallelRepo(t)
	invocations := make(chan parallelInvocation, 6)
	entered, cancelled, drained := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	var drainReleased bool
	closed := make(chan tasks.Task, 6)
	h := New(Deps{
		Store: db, StateDir: state, Specs: testAdapters(), Workspace: gitws.New(),
		BrokerFactory: func(c workflows.Catalog, a tools.Auditor, task tasks.Task) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{"script": parallelRunner{task, entered, cancelled, drained, closed}}, a)
		},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return funcAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				inv := parallelInvocation{step, make(chan struct{})}
				invocations <- inv
				select {
				case <-ctx.Done():
					return agents.Result{}, ctx.Err()
				case <-inv.release:
					id := filepath.Base(step.Workspace)
					return agents.Result{}, os.WriteFile(filepath.Join(step.Workspace, "result"), []byte(id), 0600)
				}
			}), nil
		},
	})
	config := fmt.Sprintf(`{
  "apiVersion":"goworker/v1","max_slots":3,
  "projects":{"repo":{"root":%q,"max_parallel":2},"other":{"root":%q}},
  "tools":[
    {"name":"read","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false},
    {"name":"review","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false},
    {"name":"task.submit","kind":"hub","workflows":["followup"]}
  ],
  "profiles":{"writer":{"adapter":"fake","tools":["read","task.submit"]},"reviewer":{"adapter":"fake","tools":["review"]}},
  "workflows":{"demo":{"projects":["repo","other"],"steps":[
    {"id":"write","type":"agent","profile":"writer"},{"id":"review","type":"agent","profile":"reviewer"}
  ]},"followup":{"projects":["repo","other"],"steps":[
    {"id":"look","type":"agent","profile":"reviewer"},{"id":"ok","type":"approval","of":["look"]}
  ]}}
 }`, repo, other)
	if _, err := h.Publish(ctx, []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	left, right := acceptanceSubmit(t, h), acceptanceSubmit(t, h)
	third, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "other"})
	if err != nil {
		t.Fatal(err)
	}
	startHub(t, h)
	defer func() {
		if !drainReleased {
			close(drained)
			drainReleased = true
		}
	}()
	running := map[string]parallelInvocation{}
	sessions := map[string]AgentSession{}
	for range 3 {
		inv := receiveParallel(t, invocations)
		id := filepath.Base(inv.step.Workspace)
		running[id] = inv
		task, err := db.Get(ctx, id)
		if err != nil || task.Status != tasks.Running {
			t.Fatalf("running task: %+v %v", task, err)
		}
		token, err := os.ReadFile(filepath.Join(state, "artifacts", id, AgentTokenFile))
		if err != nil {
			t.Fatal(err)
		}
		sess, ok := h.AgentSession(string(token))
		if !ok || sess.TaskID != id || sess.AttemptID != task.AttemptID || sess.Profile != "writer" {
			t.Fatalf("session = %+v, %v", sess, ok)
		}
		sessions[id] = sess
	}
	if len(running) != 3 {
		t.Fatalf("distinct worktrees = %d", len(running))
	}
	for _, task := range []tasks.Task{left, right, third} {
		inv := running[task.ID]
		if head := recoveryGit(t, inv.step.Workspace, "rev-parse", "HEAD"); head != recoveryGit(t, map[string]string{"repo": repo, "other": other}[task.Project], "rev-parse", "HEAD") {
			t.Fatalf("wrong worktree base for %s", task.ID)
		}
		result, err := h.CallTool(ctx, sessions[task.ID], "read", json.RawMessage(`{}`))
		if err != nil || string(result.Output) != string(mustJSON(t, sessions[task.ID].AttemptID)) {
			t.Fatalf("tool response for %s = %s %v", task.ID, result.Output, err)
		}
	}
	child, err := h.AgentSubmitTask(ctx, sessions[left.ID], AgentLaunch{Workflow: "followup", Inputs: json.RawMessage(`{}`)})
	if err != nil || child.ParentID != left.ID {
		t.Fatalf("child = %+v, %v", child, err)
	}
	if _, source, err := h.AgentTaskStatus(ctx, sessions[left.ID], child.ID); err != nil || source != "agent/"+left.ID {
		t.Fatalf("child source = %q %v", source, err)
	}
	if _, _, err := h.AgentTaskStatus(ctx, sessions[right.ID], child.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("other parent status = %v", err)
	}
	if err := h.Cancel(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(ctx, third.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, third.ID, tasks.Cancelled)
	if got := receiveParallel(t, closed); got.ID != third.ID {
		t.Fatalf("closed wrong broker: %s", got.ID)
	}
	if _, err := h.CallTool(ctx, sessions[third.ID], "read", json.RawMessage(`{}`)); !errors.Is(err, ErrAgentSession) {
		t.Fatalf("retired tool: %v", err)
	}

	toolDone := make(chan error, 1)
	go func() {
		_, err := h.CallTool(ctx, sessions[left.ID], "read", json.RawMessage(`{"hold":true}`))
		toolDone <- err
	}()
	receiveParallel(t, entered)
	close(running[left.ID].release)
	receiveParallel(t, cancelled)
	if _, live := h.AgentSessionForAttempt(left.ID, sessions[left.ID].AttemptID); live {
		t.Fatal("left still admits operations while draining")
	}
	close(running[right.ID].release)
	rightReview := receiveParallel(t, invocations)
	if filepath.Base(rightReview.step.Workspace) != right.ID {
		t.Fatal("another profile started before its tool drained")
	}
	close(drained)
	drainReleased = true
	if err := receiveParallel(t, toolDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("tool cancellation: %v", err)
	}
	leftReview := receiveParallel(t, invocations)
	if filepath.Base(leftReview.step.Workspace) != left.ID {
		t.Fatal("wrong worker resumed after drain")
	}
	for _, task := range []tasks.Task{left, right} {
		fresh, ok := h.AgentSessionForAttempt(task.ID, sessions[task.ID].AttemptID)
		if !ok || fresh.Profile != "reviewer" {
			t.Fatalf("review binding = %+v, %v", fresh, ok)
		}
		if _, err := h.CallTool(ctx, sessions[task.ID], "read", json.RawMessage(`{}`)); !errors.Is(err, ErrAgentSession) {
			t.Fatalf("stale profile tool: %v", err)
		}
		if _, err := h.CallTool(ctx, fresh, "read", json.RawMessage(`{}`)); !errors.Is(err, tools.ErrNotGranted) {
			t.Fatalf("review grants: %v", err)
		}
	}
	close(leftReview.release)
	close(rightReview.release)
	for _, task := range []tasks.Task{left, right} {
		done := waitForStatus(t, db, task.ID, tasks.Succeeded)
		if done.Delivery == nil || recoveryGit(t, repo, "show", done.Delivery.Branch+":result") != task.ID {
			t.Fatalf("delivery = %+v", done)
		}
		waitForNoFile(t, running[task.ID].step.Workspace)
	}
	closedIDs := map[string]bool{}
	for range 2 {
		closedIDs[receiveParallel(t, closed).ID] = true
	}
	if !closedIDs[left.ID] || !closedIDs[right.ID] {
		t.Fatalf("closed brokers = %v", closedIDs)
	}
}

type removalFailureWorkspace struct{ workspaces.Workspace }

func (removalFailureWorkspace) Remove(context.Context, string, string) error {
	return errors.New("test removal failure")
}

func TestParallelDeliveryOnCollisionOrCleanupFailure(t *testing.T) {
	for _, scenario := range []string{"collision", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			db, root, state := openTestStore(t), parallelRepo(t), t.TempDir()
			var ws workspaces.Workspace = gitws.New()
			if scenario == "cleanup" {
				ws = removalFailureWorkspace{ws}
			}
			h := New(Deps{Store: db, StateDir: state, Specs: testAdapters(), Workspace: ws,
				NewAgent: func(string, agents.Options) (agents.Agent, error) {
					return funcAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
						return agents.Result{}, os.WriteFile(filepath.Join(step.Workspace, "result"), []byte("new"), 0600)
					}), nil
				},
			})
			config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`, root)
			if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
				t.Fatal(err)
			}
			task := acceptanceSubmit(t, h)
			branch := "goworker/" + task.ID
			head := recoveryGit(t, root, "rev-parse", "HEAD")
			if scenario == "collision" {
				recoveryGit(t, root, "branch", branch, head)
			}
			startHub(t, h)
			if scenario == "collision" {
				done := waitForStatus(t, db, task.ID, tasks.Succeeded)
				if done.Delivery == nil || done.Delivery.Branch != branch+"-2" || recoveryGit(t, root, "show", branch+"-2:result") != "new" ||
					recoveryGit(t, root, "rev-parse", branch) != head {
					t.Fatalf("collision = %+v", done)
				}
				return
			}
			done := waitForStatus(t, db, task.ID, tasks.Succeeded)
			if _, err := os.Stat(filepath.Join(state, "workspaces", task.ID, "result")); err != nil {
				t.Fatal(err)
			}
			if done.Delivery == nil || recoveryGit(t, root, "show", branch+":result") != "new" {
				t.Fatalf("cleanup = %+v", done)
			}
		})
	}
}

type retirementStore struct {
	storage.Store
	blocked chan<- string
}

func (s retirementStore) Claim(ctx context.Context, retiring ...string) (tasks.Task, error) {
	var readyID string
	for _, id := range retiring {
		current, err := s.Get(ctx, id)
		if err == nil && current.Status == tasks.Ready {
			readyID = id
			break
		}
	}
	task, err := s.Store.Claim(ctx, retiring...)
	if readyID != "" && errors.Is(err, storage.ErrNotFound) {
		select {
		case s.blocked <- readyID:
		default:
		}
	}
	return task, err
}

type heldCloseRunner struct {
	parallelRunner
	closeStarted chan<- tasks.Task
	closeRelease <-chan struct{}
}

func (r heldCloseRunner) Close(string) {
	r.closeStarted <- r.task
	<-r.closeRelease
}

func TestParallelRetirementExcludesReadyTaskUntilBrokerCloses(t *testing.T) {
	for _, gate := range []string{"approval", "quota"} {
		t.Run(gate, func(t *testing.T) {
			ctx := t.Context()
			db := openTestStore(t)
			blocked := make(chan string, 1)
			closeStarted := make(chan tasks.Task, 1)
			closeRelease := make(chan struct{})
			clock := &testClock{now: time.Now().UTC()}
			spy := &quotaAgents{resumeAt: clock.Now().Add(time.Hour)}
			factory := fakeFactory
			config := runConfig
			if gate == "quota" {
				factory = spy.factory
				config = quotaConfig
			}
			h := New(Deps{
				Store: retirementStore{db, blocked}, StateDir: t.TempDir(), Specs: testAdapters(),
				Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changes")}},
				NewAgent:  factory, Now: clock.Now,
				BrokerFactory: func(c workflows.Catalog, a tools.Auditor, task tasks.Task) *tools.Broker {
					if task.AttemptID != "at_0001" {
						return tools.New(c, nil, a)
					}
					return tools.New(c, map[string]tools.Runner{"script": heldCloseRunner{
						parallelRunner: parallelRunner{task: task}, closeStarted: closeStarted, closeRelease: closeRelease,
					}}, a)
				},
			})
			if _, err := h.Publish(ctx, []byte(config), "none", false); err != nil {
				t.Fatal(err)
			}
			task := acceptanceSubmit(t, h)
			startHub(t, h)
			released := false
			defer func() {
				if !released {
					close(closeRelease)
				}
			}()
			old := receiveParallel(t, closeStarted)
			if old.ID != task.ID {
				t.Fatalf("retiring task = %s", old.ID)
			}
			if _, live := h.AgentSessionForAttempt(old.ID, old.AttemptID); live {
				t.Fatal("retiring attempt still has an active profile")
			}
			if gate == "approval" {
				item := soleApproval(t, db)
				if _, err := h.Decide(ctx, item.ID, item.Hash, tasks.Approve, ""); err != nil {
					t.Fatal(err)
				}
			} else {
				clock.Advance(2 * time.Hour)
			}
			if id := receiveParallel(t, blocked); id != task.ID {
				t.Fatalf("excluded task = %s", id)
			}
			current, err := db.Get(ctx, task.ID)
			if err != nil || current.Status != tasks.Ready || current.AttemptID != "" {
				t.Fatalf("task during teardown: %+v %v", current, err)
			}
			close(closeRelease)
			released = true
			waitForStatus(t, db, task.ID, tasks.Succeeded)
			events, err := db.Events(ctx, task.ID, tasks.EventKind(tasks.Running))
			if err != nil || len(events) != 2 || string(events[0].Data) == string(events[1].Data) {
				t.Fatalf("claim events = %+v %v", events, err)
			}
		})
	}
}

func TestParallelShutdownJoinsEveryWorker(t *testing.T) {
	db := openTestStore(t)
	started := make(chan struct{}, 3)
	closing := make(chan tasks.Task, 3)
	release := make(chan struct{})
	h := New(Deps{
		Store: db, StateDir: t.TempDir(), Specs: testAdapters(), Workspace: stubWorkspace{},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return funcAgent(func(ctx context.Context, _ agents.Step, _ func(agents.Event)) (agents.Result, error) {
				started <- struct{}{}
				<-ctx.Done()
				return agents.Result{}, ctx.Err()
			}), nil
		},
		BrokerFactory: func(c workflows.Catalog, a tools.Auditor, task tasks.Task) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{"script": heldCloseRunner{
				parallelRunner: parallelRunner{task: task}, closeStarted: closing, closeRelease: release,
			}}, a)
		},
	})
	config := strings.Replace(quotaConfig, `"apiVersion"`, `"max_slots":3,"apiVersion"`, 1)
	config = strings.Replace(config, `"root":"/repo"`, `"root":"/repo","max_parallel":3`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		acceptanceSubmit(t, h)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	for range 3 {
		receiveParallel(t, started)
	}
	stop()
	ids := map[string]bool{}
	for range 3 {
		task := receiveParallel(t, closing)
		ids[task.ID] = true
		waitForStatus(t, db, task.ID, tasks.Ready)
	}
	if len(ids) != 3 {
		t.Fatalf("workers stopped = %v", ids)
	}
	select {
	case err := <-done:
		t.Fatalf("dispatcher returned before workers finished: %v", err)
	default:
	}
	close(release)
	released = true
	if err := receiveParallel(t, done); err != nil {
		t.Fatal(err)
	}
}

type sweepRetryWorkspace struct {
	deliveryWorkspace
	target    string
	failed    chan<- struct{}
	removed   chan<- struct{}
	canRemove atomic.Bool
}

func (w *sweepRetryWorkspace) Remove(_ context.Context, _ string, path string) error {
	if path != w.target {
		return nil
	}
	if !w.canRemove.Load() {
		select {
		case w.failed <- struct{}{}:
		default:
		}
		return errors.New("test sweep failure")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	w.removed <- struct{}{}
	return nil
}

func TestParallelTerminalSweepRetriesWithoutBlockingClaims(t *testing.T) {
	db, state := openTestStore(t), t.TempDir()
	failed, removed := make(chan struct{}, 1), make(chan struct{}, 1)
	ws := &sweepRetryWorkspace{failed: failed, removed: removed}
	h := New(Deps{Store: db, StateDir: state, Specs: testAdapters(), Workspace: ws, NewAgent: fakeFactory})
	if _, err := h.Publish(t.Context(), []byte(quotaConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	terminal := acceptanceSubmit(t, h)
	if err := h.Cancel(t.Context(), terminal.ID); err != nil {
		t.Fatal(err)
	}
	ws.target = filepath.Join(state, "workspaces", terminal.ID)
	if err := os.MkdirAll(ws.target, 0700); err != nil {
		t.Fatal(err)
	}
	startHub(t, h)
	receiveParallel(t, failed)
	next := acceptanceSubmit(t, h)
	waitForStatus(t, db, next.ID, tasks.Succeeded)
	ws.canRemove.Store(true)
	receiveParallel(t, removed)
	if _, err := os.Stat(ws.target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("terminal worktree remains: %v", err)
	}
}

const twoProjectConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"},"other":{"root":"/other"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{
		"gated":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"},
			{"id":"review","type":"approval","of":["implement"]}
		]},
		"plain":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"}
		]}
	},
	"approvals":{"timeout":"1h"}
}`

func TestPendingApprovalDoesNotBlockAnotherProject(t *testing.T) {
	db := openTestStore(t)
	h := revisionHub(t, db, t.TempDir(), &stepLog{}, nil)
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	behind := submitOn(t, h, "plain", "repo")
	other := submitOn(t, h, "plain", "other")

	waitForStatus(t, db, other.ID, tasks.Succeeded)
	time.Sleep(100 * time.Millisecond) // several scheduler passes
	if got, err := db.Get(t.Context(), behind.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("second task of the waiting project = %+v, %v; want queued", got, err)
	}
	if got, _ := db.Get(t.Context(), waiting.ID); got.Status != tasks.AwaitingApproval {
		t.Fatalf("waiting task = %+v", got)
	}

	if _, err := h.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, waiting.ID, tasks.Succeeded)
	waitForStatus(t, db, behind.ID, tasks.Succeeded)
}

func TestApprovalExpiresWhileAnotherProjectRuns(t *testing.T) {
	db := openTestStore(t)
	log := &stepLog{}
	var clock atomic.Int64
	clock.Store(time.Now().UTC().UnixNano())
	h := revisionHub(t, db, t.TempDir(), log, func() time.Time { return time.Unix(0, clock.Load()) })
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	log.hang.Store(true)
	running := submitOn(t, h, "plain", "other")
	waitForStatus(t, db, running.ID, tasks.Running)

	clock.Store(approval.Expires.Add(time.Second).UnixNano())
	h.notify.signal()
	failed := waitForStatus(t, db, waiting.ID, tasks.Failed)
	if failed.Reason != "approval_expired" {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got, _ := db.Get(t.Context(), running.ID); got.Status != tasks.Running {
		t.Fatalf("running task = %+v", got)
	}
	if err := h.Cancel(t.Context(), running.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, running.ID, tasks.Cancelled)
}

func TestWaitingTaskIsCancelledWhileAnotherProjectRuns(t *testing.T) {
	db := openTestStore(t)
	log := &stepLog{}
	h := revisionHub(t, db, t.TempDir(), log, nil)
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	log.hang.Store(true)
	running := submitOn(t, h, "plain", "other")
	waitForStatus(t, db, running.ID, tasks.Running)
	if err := h.Cancel(t.Context(), waiting.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, waiting.ID, tasks.Cancelled)
	if got, _ := db.Get(t.Context(), running.ID); got.Status != tasks.Running {
		t.Fatalf("running task = %+v", got)
	}
	if err := h.Cancel(t.Context(), running.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, running.ID, tasks.Cancelled)
}

func TestRequestChangesDoesNotContinueAnotherProfileSession(t *testing.T) {
	const config = `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"a":{"adapter":"fake"},"b":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"implement","type":"agent","profile":"a"},{"id":"review","type":"agent","profile":"b"},{"id":"approval","type":"approval","of":["implement","review"]}]}},"approvals":{"timeout":"1h"}}`
	db := openTestStore(t)
	log := &stepLog{}
	var calls atomic.Int32
	h := New(Deps{Store: db, Workspace: &acceptanceWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
		id := ""
		if calls.Add(1) == 1 {
			id = "sess-a"
		}
		return loggingAgent{inner: fake.New(fake.Config{Message: "done", SessionID: id}), name: name, log: log}, nil
	}})
	startHub(t, h)
	publishConfig(t, h, config)
	task := acceptanceSubmit(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	if _, err := h.RequestChanges(t.Context(), approval.ID, approval.Hash, "revise"); err != nil {
		t.Fatal(err)
	}
	nextApproval(t, db, approval.ID)
	steps := log.all()
	if len(steps) != 3 || steps[2].step.Session != "" {
		t.Fatalf("steps = %+v", steps)
	}
}
