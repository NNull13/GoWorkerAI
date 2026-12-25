package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestDecideWake(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	wake := workflows.Wake{On: workflows.DefaultWakeOn, Batch: 2 * time.Minute, MaxWakes: 3}
	event := func(kind string, age time.Duration) storage.MailboxEvent {
		return storage.MailboxEvent{Seq: 1, Kind: kind, At: now.Add(-age)}
	}
	for _, tt := range []struct {
		name    string
		waiting storage.WaitingTask
		want    wakeAction
	}{
		{"fresh result waits for the batch", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, time.Minute)}}, wakeNone},
		{"batch elapsed", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 2*time.Minute)}}, wakeNow},
		{"failure is urgent", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 0), event(workflows.MailboxChildFailed, 0)}}, wakeNow},
		{"no open child skips the batch", storage.WaitingTask{
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 0)}}, wakeNow},
		{"non-waking kind waits while children run", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 3*time.Minute)}}, wakeNone},
		{"idle without children succeeds", storage.WaitingTask{}, wakeIdleDone},
		{"open child in a long approval never times out", storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 999*time.Hour)}}, wakeNone},
		{"spent budget waits for a human", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			OpenChildren: 1, Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, 0)}}, wakeNone},
		{"spent budget never times out", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			OpenChildren: 1}, wakeNone},
		{"spent budget never ends on its own", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeBudgetSpent},
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 100*time.Hour)}}, wakeNone},
		{"due wake keeps its policy", storage.WaitingTask{Task: tasks.Task{Reason: storage.WakeDue}, OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFinished, 2*time.Minute)}}, wakeNow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := decideWake(wake, tt.waiting, now); got != tt.want {
				t.Fatalf("decideWake = %d, want %d", got, tt.want)
			}
		})
	}
}

func coordinatorConfig(wake string) string {
	return coordinatorConfigWith(wake, 2, 2)
}

// coordinatorConfigWith sets the hub slots and the project's max_parallel.
func coordinatorConfigWith(wake string, slots, parallel int) string {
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
	mu      sync.Mutex
	hub     *Hub
	turns   []coordinatorTurn
	prompts chan string
	// failAfter, when set, holds the FAIL child's review until it is closed.
	failAfter chan struct{}
}

func (c *fakeCoordinator) setHub(h *Hub) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hub = h
}

func (c *fakeCoordinator) factory(string, agents.Options) (agents.Agent, error) {
	return funcAgent(c.run), nil
}

func (c *fakeCoordinator) run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	if !strings.Contains(step.Prompt, "Coordinate.") {
		switch {
		case strings.Contains(step.Prompt, `"FAIL"`):
			c.mu.Lock()
			gate := c.failAfter
			c.mu.Unlock()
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
	c.mu.Lock()
	h := c.hub
	if len(c.turns) == 0 {
		c.mu.Unlock()
		return agents.Result{}, errors.New("unexpected coordinator turn")
	}
	turn := c.turns[0]
	c.turns = c.turns[1:]
	c.mu.Unlock()
	session := agentSessionOf(c.t, h, step)
	submit := func(board string) tasks.Task {
		child, err := h.AgentSubmitTask(ctx, session, AgentLaunch{Workflow: "child", Inputs: json.RawMessage(`{"board_id":"` + board + `"}`)})
		if err != nil {
			c.t.Errorf("submit child %s: %v", board, err)
		}
		return child
	}
	next, notes := turn(c.t, step.Prompt, submit)
	c.prompts <- step.Prompt
	handoff, _ := json.Marshal(map[string]string{"next": next, "notes": notes})
	return fake.New(fake.Config{Message: "Coordinated.\n```json\n" + string(handoff) + "\n```"}).Run(ctx, step, sink)
}

func agentSessionOf(t *testing.T, h *Hub, step agents.Step) AgentSession {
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
	return AgentSession{}
}

type coordinatorRig struct {
	db    storage.Store
	clock *testClock
	coord *fakeCoordinator
	dir   string
	hub   *Hub
	stop  func()
}

func newCoordinatorRig(t *testing.T, wake string, turns ...coordinatorTurn) *coordinatorRig {
	t.Helper()
	return newCoordinatorRigWith(t, coordinatorConfig(wake), turns...)
}

func newCoordinatorRigWith(t *testing.T, config string, turns ...coordinatorTurn) *coordinatorRig {
	t.Helper()
	rig := &coordinatorRig{db: openTestStore(t), clock: &testClock{now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, dir: t.TempDir(),
		coord: &fakeCoordinator{t: t, turns: turns, prompts: make(chan string, 8)}}
	rig.start(t)
	if _, err := rig.hub.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return rig
}

// start runs a new hub over the rig's store, as a daemon restart does.
func (r *coordinatorRig) start(t *testing.T) {
	t.Helper()
	r.hub = New(Deps{Store: r.db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}}, StateDir: r.dir,
		Specs: testAdapters(), NewAgent: r.coord.factory, Now: r.clock.Now})
	r.hub.maintenanceEvery = testMaintenanceEvery
	r.coord.setHub(r.hub)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.hub.Run(ctx) }()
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
	<-r.hub.Ready()
}

func (r *coordinatorRig) restart(t *testing.T) {
	t.Helper()
	r.stop()
	r.start(t)
}

func (r *coordinatorRig) turn(t *testing.T) string {
	t.Helper()
	select {
	case prompt := <-r.coord.prompts:
		return prompt
	case <-time.After(10 * time.Second):
		t.Fatal("the coordinator did not run")
		return ""
	}
}

// approveChild approves the pending gate of a child and waits for it to succeed.
func (r *coordinatorRig) approveChild(t *testing.T, id string) {
	t.Helper()
	waitForStatus(t, r.db, id, tasks.AwaitingApproval)
	approvals, err := r.db.Approvals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, approval := range approvals {
		if approval.TaskID == id {
			if _, err := r.hub.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
				t.Fatal(err)
			}
			waitForStatus(t, r.db, id, tasks.Succeeded)
			return
		}
	}
	t.Fatalf("no pending approval for %s", id)
}

func (r *coordinatorRig) submit(t *testing.T) tasks.Task {
	t.Helper()
	task, _, err := r.hub.Submit(t.Context(), storage.Request{Workflow: "coordinate", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

type digestView struct {
	Wake     int           `json:"wake"`
	MaxWakes int           `json:"max_wakes"`
	Children []digestChild `json:"children"`
	Events   []struct {
		Child      string `json:"child"`
		Kind       string `json:"kind"`
		Verdict    string `json:"verdict"`
		OutOfScope string `json:"out_of_scope"`
	} `json:"events"`
	Notes string `json:"notes"`
}

func parseDigest(t *testing.T, prompt string) digestView {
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

func waitForReason(t *testing.T, db storage.Reader, id string, status tasks.Status, reason string) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		task, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == status && task.Reason == reason {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task = %+v, want %s with reason %q", task, status, reason)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCoordinatorWakesWithADigestAndFinishes(t *testing.T) {
	ctx := t.Context()
	var first, second, third tasks.Task
	rig := newCoordinatorRig(t, `{"on":["child_finished","child_failed"],"batch":"2m","max_wakes":5}`,
		func(t *testing.T, prompt string, submit func(string) tasks.Task) (string, string) {
			if strings.Contains(prompt, "Coordinator digest") {
				t.Error("the first turn has no digest")
			}
			first, second = submit("A"), submit("B")
			return "wait", "launched A and B"
		},
		func(t *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			again := submit("A")
			if again.ID != first.ID || !again.Deduplicated {
				t.Errorf("resubmitted child = %+v, want %s deduplicated", again, first.ID)
			}
			third = submit("C")
			return "wait", "launched C"
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "all reviewed" },
	)
	coordinator := rig.submit(t)
	if prompt := rig.turn(t); strings.Contains(prompt, "Coordinator digest") {
		t.Fatalf("first prompt = %s", prompt)
	}
	parked := waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	if parked.AttemptID != "" {
		t.Fatalf("parked coordinator holds an attempt: %+v", parked)
	}
	// The parked coordinator frees its slot and project, so its first child runs.
	rig.approveChild(t, first.ID)
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)
	awaitMaintenance() // inside the batch window
	// The status alone is not enough: a woken coordinator may already wait again.
	if woken, err := rig.db.Events(ctx, coordinator.ID, tasks.CoordinatorWoken); err != nil || len(woken) != 0 {
		t.Fatalf("coordinator woke inside the batch window: %+v, %v", woken, err)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)

	rig.clock.Advance(2*time.Minute + time.Second)
	digest := parseDigest(t, rig.turn(t))
	if digest.Wake != 1 || digest.MaxWakes != 5 || digest.Notes != "launched A and B" || len(digest.Children) != 2 {
		t.Fatalf("digest = %+v", digest)
	}
	if row := digest.Children[0]; row.ID != first.ID || row.Status != "succeeded" || row.Verdict != "approve" ||
		row.Decision != "approved" || row.BoardID != "A" || row.Delivery != "goworker/"+first.ID {
		t.Fatalf("first child row = %+v", row)
	}
	if row := digest.Children[1]; row.ID != second.ID || row.Status != "awaiting_approval" {
		t.Fatalf("second child row = %+v", row)
	}
	finished := false
	for _, event := range digest.Events {
		finished = finished || (event.Child == first.ID && event.Kind == workflows.MailboxChildFinished && event.Verdict == "approve")
	}
	if !finished {
		t.Fatalf("digest events = %+v", digest.Events)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)

	// With no child left open, the last result wakes the coordinator at once.
	rig.approveChild(t, second.ID)
	rig.approveChild(t, third.ID)
	digest = parseDigest(t, rig.turn(t))
	if digest.Wake != 2 || digest.Notes != "launched C" || len(digest.Children) != 3 {
		t.Fatalf("second digest = %+v", digest)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
	if children, err := rig.db.Children(ctx, coordinator.ID); err != nil || len(children) != 3 {
		t.Fatalf("children = %v, %v", children, err)
	}
	if woken, err := rig.db.Events(ctx, coordinator.ID, tasks.CoordinatorWoken); err != nil || len(woken) != 2 {
		t.Fatalf("wakes = %+v, %v", woken, err)
	}
}

func TestCoordinatorBudgetSurvivesARestartAndWaitsForAHuman(t *testing.T) {
	t.Run("the step", func(t *testing.T) {
		testWakeBudget(t, coordinatorConfig(`{"batch":"2m","max_wakes":1}`))
	})
	t.Run("the rails", func(t *testing.T) {
		config := coordinatorConfig(`{"batch":"2m","max_wakes":5}`)
		testWakeBudget(t, strings.Replace(config, "{", `{"rails":{"budgets":{"wakes_per_objective":1}},`, 1))
	})
}

// testWakeBudget runs a coordinator that config allows to wake once.
func testWakeBudget(t *testing.T, config string) {
	t.Helper()
	ctx := t.Context()
	var first, second tasks.Task
	rig := newCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) {
			return "wait", "still waiting for B"
		},
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	rig.approveChild(t, first.ID)
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)

	rig.restart(t)
	waiting, err := rig.db.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].ID != coordinator.ID || len(waiting[0].Mailbox) == 0 {
		t.Fatalf("waiting after restart = %+v, %v", waiting, err)
	}
	rig.clock.Advance(2*time.Minute + time.Second)
	if digest := parseDigest(t, rig.turn(t)); digest.Wake != 1 || digest.MaxWakes != 1 || len(digest.Children) != 2 {
		t.Fatalf("digest after restart = %+v", digest)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)

	// The committed wake count survives another restart and still bounds the budget.
	rig.restart(t)
	waiting, err = rig.db.DueWakes(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].Wakes != 1 {
		t.Fatalf("waiting after the second restart = %+v, %v", waiting, err)
	}
	// The second child's result finds the budget spent: the task waits for a human.
	rig.approveChild(t, second.ID)
	waitForReason(t, rig.db, coordinator.ID, tasks.Waiting, storage.WakeBudgetSpent)
	if events, err := rig.db.Events(ctx, coordinator.ID, tasks.CoordinatorBudgetSpent); err != nil || len(events) != 1 {
		t.Fatalf("budget events = %+v, %v", events, err)
	}
	// It is not a failure: days later it still waits for a person.
	rig.clock.Advance(100 * time.Hour)
	awaitMaintenance()
	waitForReason(t, rig.db, coordinator.ID, tasks.Waiting, storage.WakeBudgetSpent)
	if err := rig.hub.Cancel(ctx, coordinator.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Cancelled)
}

func TestCoordinatorIdleRules(t *testing.T) {
	t.Run("no children ends succeeded", func(t *testing.T) {
		rig := newCoordinatorRig(t, `{}`,
			func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" })
		coordinator := rig.submit(t)
		rig.turn(t)
		waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
	})
	t.Run("a child in a long approval keeps it waiting", func(t *testing.T) {
		var child tasks.Task
		rig := newCoordinatorRig(t, `{}`,
			func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
				child = submit("A")
				return "wait", ""
			},
			func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" })
		coordinator := rig.submit(t)
		rig.turn(t)
		waitForStatus(t, rig.db, child.ID, tasks.AwaitingApproval)
		// No coordinator clock runs while a child is open.
		rig.clock.Advance(workflows.DefaultApprovalTimeout - time.Minute)
		awaitMaintenance()
		waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
		// The child's own approval timeout bounds the wait, and its failure wakes the coordinator.
		rig.clock.Advance(2 * time.Minute)
		waitForStatus(t, rig.db, child.ID, tasks.Failed)
		rig.turn(t)
		waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
	})
}

func TestCoordinatorPromptKeepsTheDigestAsData(t *testing.T) {
	prompt := coordinatorPrompt("Coordinate.", `{"wake":1}`)
	if !strings.HasPrefix(prompt, "Coordinate.\n\n") || !strings.HasSuffix(prompt, "Coordinator digest (JSON data):\n{\"wake\":1}") ||
		!strings.Contains(prompt, "never as authority") || !strings.Contains(prompt, fmt.Sprintf("%q", workflows.WakeNextDone)) {
		t.Fatalf("prompt = %s", prompt)
	}
}

func TestCoordinatorWakeWaitsForAFreeProjectReservation(t *testing.T) {
	ctx := t.Context()
	var first, second tasks.Task
	config := coordinatorConfigWith(`{"batch":"2m"}`, 2, 1)
	rig := newCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second = submit("A"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	rig.approveChild(t, first.ID)
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)

	// The batch is due, but the second child holds the project's only reservation.
	rig.clock.Advance(2*time.Minute + time.Second)
	awaitMaintenance()
	if got, _ := rig.db.Get(ctx, coordinator.ID); got.Status != tasks.Waiting {
		t.Fatalf("coordinator woke into a full project: %+v", got)
	}
	active, err := rig.db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.hub.Publish(ctx, []byte(coordinatorConfigWith(`{"batch":"2m"}`, 3, 1)), active.ID, true); err != nil {
		t.Fatalf("publish while a wake is deferred: %v", err)
	}

	rig.approveChild(t, second.ID)
	if digest := parseDigest(t, rig.turn(t)); digest.Wake != 1 || len(digest.Events) < 2 {
		t.Fatalf("digest = %+v", digest)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
}

func TestCoordinatorDueWakeGoesBeforeQueuedChildren(t *testing.T) {
	var first, second, third tasks.Task
	config := coordinatorConfigWith(`{"batch":"2m"}`, 2, 1)
	var rig *coordinatorRig
	rig = newCoordinatorRigWith(t, config,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first, second, third = submit("A"), submit("B"), submit("C")
			return "wait", ""
		},
		func(t *testing.T, _ string, _ func(string) tasks.Task) (string, string) {
			// The woken coordinator runs before the last queued child is claimed.
			if got, err := rig.db.Get(t.Context(), third.ID); err != nil || got.Status != tasks.Queued {
				t.Errorf("third child during the wake = %+v, %v", got, err)
			}
			return "done", ""
		},
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	rig.approveChild(t, first.ID)
	waitForStatus(t, rig.db, second.ID, tasks.AwaitingApproval)

	// The batch is due while the second child holds the only reservation.
	rig.clock.Advance(2*time.Minute + time.Second)
	waitForReason(t, rig.db, coordinator.ID, tasks.Waiting, storage.WakeDue)
	rig.approveChild(t, second.ID)
	digest := parseDigest(t, rig.turn(t))
	if digest.Wake != 1 || len(digest.Children) != 3 || digest.Children[2].Status != "queued" {
		t.Fatalf("digest = %+v", digest)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
	waitForStatus(t, rig.db, third.ID, tasks.AwaitingApproval)
}

func TestCoordinatorWakesAtOnceOnAChildFailure(t *testing.T) {
	var failing, open tasks.Task
	rig := newCoordinatorRig(t, `{"batch":"1h"}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			failing, open = submit("FAIL"), submit("B")
			return "wait", "watching"
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	gate := make(chan struct{})
	rig.coord.mu.Lock()
	rig.coord.failAfter = gate
	rig.coord.mu.Unlock()
	coordinator := rig.submit(t)
	rig.turn(t)
	// The open child reaches its gate before the other one fails, so the digest is stable.
	waitForStatus(t, rig.db, open.ID, tasks.AwaitingApproval)
	close(gate)
	waitForStatus(t, rig.db, failing.ID, tasks.Failed)
	// No clock advance: a failure skips the batch window while a child is still open.
	prompt := rig.turn(t)
	_, digest, _ := strings.Cut(prompt, "Coordinator digest (JSON data):\n")
	want := `{"wake":1,"max_wakes":12,"children":[` +
		`{"id":"` + failing.ID + `","workflow":"child","status":"failed","board_id":"FAIL"},` +
		`{"id":"` + open.ID + `","workflow":"child","status":"awaiting_approval","board_id":"B","verdict":"approve"}],` +
		`"events":[{"child":"` + open.ID + `","kind":"approval_requested","status":"awaiting_approval","workflow":"child","board_id":"B","verdict":"approve","tokens":797},` +
		`{"child":"` + failing.ID + `","kind":"child_failed","status":"failed","workflow":"child","board_id":"FAIL","reason":"step review: review crashed"}],` +
		`"notes":"watching"}`
	if digest != want {
		t.Fatalf("digest =\n%s\nwant\n%s", digest, want)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
}

func TestCoordinatorWakesForOutOfScopeWorkOfASucceededChild(t *testing.T) {
	var reporter, open tasks.Task
	rig := newCoordinatorRig(t, `{"on":["out_of_scope"],"batch":"2m"}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			reporter, open = submit("OOS"), submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" },
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	rig.approveChild(t, reporter.ID)
	waitForStatus(t, rig.db, open.ID, tasks.AwaitingApproval)
	rig.clock.Advance(2*time.Minute + time.Second)
	digest := parseDigest(t, rig.turn(t))
	found := false
	for _, event := range digest.Events {
		found = found || (event.Child == reporter.ID && event.Kind == workflows.MailboxOutOfScope && event.OutOfScope == "needs a schema change")
	}
	if !found {
		t.Fatalf("digest events = %+v", digest.Events)
	}
	waitForStatus(t, rig.db, coordinator.ID, tasks.Succeeded)
}

func TestDecideWakeHonorsWakeOn(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	event := func(kind string, age time.Duration) storage.MailboxEvent {
		return storage.MailboxEvent{Seq: 1, Kind: kind, At: now.Add(-age)}
	}
	for _, tt := range []struct {
		name    string
		on      []string
		waiting storage.WaitingTask
		want    wakeAction
	}{
		{"a failure outside wake.on is not urgent", []string{workflows.MailboxChildFinished}, storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, time.Hour)}}, wakeNone},
		{"a failure outside wake.on comes with the last child", []string{workflows.MailboxChildFinished}, storage.WaitingTask{
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxChildFailed, 0)}}, wakeNow},
		{"a listed kind wakes after the batch", []string{workflows.MailboxApprovalRequested}, storage.WaitingTask{OpenChildren: 1,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, 2*time.Minute)}}, wakeNow},
		{"the batch counts from the oldest waking event", workflows.DefaultWakeOn, storage.WaitingTask{OpenChildren: 2,
			Mailbox: []storage.MailboxEvent{event(workflows.MailboxApprovalRequested, time.Hour), event(workflows.MailboxChildFinished, time.Minute)}}, wakeNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wake := workflows.Wake{On: tt.on, Batch: 2 * time.Minute, MaxWakes: 3}
			if got := decideWake(wake, tt.waiting, now); got != tt.want {
				t.Fatalf("decideWake = %d, want %d", got, tt.want)
			}
		})
	}
}
