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
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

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
	child, err := h.AgentSubmitTask(ctx, sessions[left.ID], "followup", "", json.RawMessage(`{}`))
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
