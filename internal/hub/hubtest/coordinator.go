package hubtest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/coordination"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func CoordinatorConfig(wake string) string {
	return CoordinatorConfigWith(wake, 2, 2)
}

// CoordinatorConfigWith sets the hub slots and the project's max_parallel.
func CoordinatorConfigWith(wake string, slots, parallel int) string {
	return `{
  "apiVersion":"goworker/v1","max_slots":` + strconv.Itoa(slots) + `,
  "projects":{"repo":{"root":"/repo","max_parallel":` + strconv.Itoa(parallel) + `}},
  "tools":[{"name":"task.submit","kind":"hub","workflows":["child"],"max_children":5}],
  "profiles":{"coord":{"adapter":"fake","tools":["task.submit"]},"worker":{"adapter":"fake"}},
  "workflows":{
    "coordinate":{"projects":["repo"],"steps":[{"id":"coordinate","type":"agent","profile":"coord","prompt":"Coordinate.",
      "wake":` + wake + `,
      "output":{"fields":[{"name":"next","type":"string","required":true,"max_bytes":8,"enum":["wait","done"]},
        {"name":"notes","type":"string","max_bytes":8000}]}}]},
    "child":{"projects":["repo"],"inputs":{"board_id":{"type":"string","max_bytes":32}},"steps":[
      {"id":"review","type":"agent","profile":"worker","prompt":"Review.",
        "output":{"fields":[{"name":"verdict","type":"string","required":true,"max_bytes":16},
          {"name":"out_of_scope","type":"string","max_bytes":600}]}},
      {"id":"ok","type":"approval","of":["review"]}]}
  }
}`
}

// coordinatorTurn is one run of the fake coordinator. It may submit children
// and returns its next value and notes.
type coordinatorTurn func(t *testing.T, prompt string, submit func(board string) tasks.Task) (next, notes string)

// fakeCoordinator plays scripted coordinator turns and answers child reviews.
type fakeCoordinator struct {
	t       *testing.T
	Mu      sync.Mutex
	hub     *hub.Hub
	turns   []coordinatorTurn
	Prompts chan string
	// FailAfter, when set, holds the FAIL child's review until it is closed.
	FailAfter chan struct{}
}

func (c *fakeCoordinator) setHub(h *hub.Hub) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.hub = h
}

func (c *fakeCoordinator) factory(string, agents.Options) (agents.Agent, error) {
	return FuncAgent(c.run), nil
}

func (c *fakeCoordinator) run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	if !strings.Contains(step.Prompt, "Coordinate.") {
		switch {
		case strings.Contains(step.Prompt, `"FAIL"`):
			c.Mu.Lock()
			gate := c.FailAfter
			c.Mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					return agents.Result{}, ctx.Err()
				}
			}
			return agents.Result{}, errors.New("review crashed")
		case strings.Contains(step.Prompt, `"OOS"`):
			return fake.New(fake.Config{Message: "Reviewed.\n```json\n{\"verdict\":\"approve\",\"out_of_scope\":\"needs a schema change\"}\n```"}).Run(ctx, step, sink)
		}
		return fake.New(fake.Config{Message: "Reviewed.\n```json\n{\"verdict\":\"approve\"}\n```"}).Run(ctx, step, sink)
	}
	c.Mu.Lock()
	h := c.hub
	if len(c.turns) == 0 {
		c.Mu.Unlock()
		return agents.Result{}, errors.New("unexpected coordinator turn")
	}
	turn := c.turns[0]
	c.turns = c.turns[1:]
	c.Mu.Unlock()
	session := agentSessionOf(c.t, h, step)
	submit := func(board string) tasks.Task {
		child, err := h.AgentSubmitTask(ctx, session, sessions.AgentLaunch{Workflow: "child", Inputs: json.RawMessage(`{"board_id":"` + board + `"}`)})
		if err != nil {
			c.t.Errorf("submit child %s: %v", board, err)
		}
		return child
	}
	next, notes := turn(c.t, step.Prompt, submit)
	c.Prompts <- step.Prompt
	handoff, _ := json.Marshal(map[string]string{"next": next, "notes": notes})
	return fake.New(fake.Config{Message: "Coordinated.\n```json\n" + string(handoff) + "\n```"}).Run(ctx, step, sink)
}

func agentSessionOf(t *testing.T, h *hub.Hub, step agents.Step) sessions.AgentSession {
	t.Helper()
	for _, env := range step.Env {
		path, ok := strings.CutPrefix(env, "GOWORKER_AGENT_TOKEN_FILE=")
		if !ok {
			continue
		}
		token, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		session, ok := h.AgentSession(string(token))
		if !ok {
			t.Fatal("coordinator session is not live")
		}
		return session
	}
	t.Fatal("coordinator step has no agent token")
	return sessions.AgentSession{}
}

type CoordinatorRig struct {
	Db    storage.Store
	Clock *Clock
	Coord *fakeCoordinator
	dir   string
	Hub   *hub.Hub
	stop  func()
}

func NewCoordinatorRig(t *testing.T, wake string, turns ...coordinatorTurn) *CoordinatorRig {
	t.Helper()
	return NewCoordinatorRigWith(t, CoordinatorConfig(wake), turns...)
}

func NewCoordinatorRigWith(t *testing.T, config string, turns ...coordinatorTurn) *CoordinatorRig {
	t.Helper()
	rig := &CoordinatorRig{Db: OpenStore(t), Clock: &Clock{At: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, dir: t.TempDir(),
		Coord: &fakeCoordinator{t: t, turns: turns, Prompts: make(chan string, 8)}}
	rig.start(t)
	if _, err := rig.Hub.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return rig
}

// start runs a new hub over the rig's store, as a daemon restart does.
func (r *CoordinatorRig) start(t *testing.T) {
	t.Helper()
	r.Hub = hub.New(hub.Deps{Store: r.Db, Workspace: DeliveryWorkspace{StubWorkspace: StubWorkspace{Diff: []byte("changed")}}, StateDir: r.dir,
		Specs: Adapters(), NewAgent: r.Coord.factory, Now: r.Clock.Now})
	Quicken(r.Hub)
	r.Coord.setHub(r.Hub)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Hub.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("run hub: %v", err)
			}
		})
	}
	r.stop = stop
	t.Cleanup(stop)
	<-r.Hub.Ready()
}

func (r *CoordinatorRig) Restart(t *testing.T) {
	t.Helper()
	r.stop()
	r.start(t)
}

func (r *CoordinatorRig) Turn(t *testing.T) string {
	t.Helper()
	select {
	case prompt := <-r.Coord.Prompts:
		return prompt
	case <-time.After(10 * time.Second):
		t.Fatal("the coordinator did not run")
		return ""
	}
}

// ApproveChild approves the pending gate of a child and waits for it to succeed.
func (r *CoordinatorRig) ApproveChild(t *testing.T, id string) {
	t.Helper()
	WaitForStatus(t, r.Db, id, tasks.AwaitingApproval)
	approvals, err := r.Db.Approvals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, approval := range approvals {
		if approval.TaskID == id {
			if _, err := r.Hub.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
				t.Fatal(err)
			}
			WaitForStatus(t, r.Db, id, tasks.Succeeded)
			return
		}
	}
	t.Fatalf("no pending approval for %s", id)
}

func (r *CoordinatorRig) Submit(t *testing.T) tasks.Task {
	t.Helper()
	task, _, err := r.Hub.Submit(t.Context(), storage.Request{Workflow: "coordinate", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

type digestView struct {
	Wake     int                        `json:"wake"`
	MaxWakes int                        `json:"max_wakes"`
	Children []coordination.DigestChild `json:"children"`
	Events   []struct {
		Child      string `json:"child"`
		Kind       string `json:"kind"`
		Verdict    string `json:"verdict"`
		OutOfScope string `json:"out_of_scope"`
	} `json:"events"`
	Notes string `json:"notes"`
}

func ParseDigest(t *testing.T, prompt string) digestView {
	t.Helper()
	_, data, ok := strings.Cut(prompt, "Coordinator digest (JSON data):\n")
	if !ok {
		t.Fatalf("prompt has no digest:\n%s", prompt)
	}
	var digest digestView
	if err := json.Unmarshal([]byte(data), &digest); err != nil {
		t.Fatalf("digest %q: %v", data, err)
	}
	return digest
}
