package execution_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

const twoTasks = `{"tasks":[{"text":"first"},{"text":"second"},{"text":"first"}]}`

func sendHub(t *testing.T, store storage.Store, list, settings, rails string) (*hub.Hub, tasks.Task) {
	t.Helper()
	return sendHubUpTo(t, store, list, settings, rails, 8)
}

// sendHubUpTo is sendHub with children that take a summary of up to limit bytes.
func sendHubUpTo(t *testing.T, store storage.Store, list, settings, rails string, limit int) (*hub.Hub, tasks.Task) {
	t.Helper()
	config := fmt.Sprintf(`{
  "apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},
  "profiles":{"reader":{"adapter":"fake","access":"read_only"}},
  "workflows":{
   "parent":{"projects":["repo"],"steps":[
    {"id":"split","type":"agent","profile":"reader","prompt":"Split the request.",
     "output":{"max_bytes":65536,"fields":[{"name":"tasks","type":"list","max_items":3,"required":true,"fields":[{"name":"text","type":"string","max_bytes":65536,"required":true}]}]}},
    {"id":"send","type":"workflow","workflow":"child","for_each":"split.tasks","with":{"summary":{"from":"item.text"}}%s}]},
   "child":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":%d,"required":true}},
     "steps":[{"id":"read","type":"agent","profile":"reader","prompt":"Read the task."}]}
  }%s}`, settings, limit, rails)
	h := hub.New(hub.Deps{Store: store, Workspace: hubtest.MemoWorkspace{}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				// The hub asks for an invalid list once more, with another prompt.
				message := list
				if strings.Contains(step.Prompt, "Read the task.") {
					message = "Child finished."
				}
				return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
			}), nil
		}})
	ctx := t.Context()
	if _, err := h.Publish(ctx, []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, parent
}

func TestWorkflowSendWaitsForAllChildren(t *testing.T) {
	for _, tt := range []struct {
		name, options string
		want          tasks.Status
	}{
		{"stop", "", tasks.Failed},
		{"continue", `,"on_failure":"continue"`, tasks.Succeeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			h, parent := sendHub(t, db, twoTasks, tt.options, "")
			if err := h.SetStartApproval(ctx, true); err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			parked := hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
			children := sentChildren(t, db, parent.ID, 2)
			unrelated, _, err := h.Submit(ctx, storage.Request{Workflow: "child", Project: "repo", Source: "agent", ParentTaskID: parent.ID, Inputs: json.RawMessage(`{"summary":"other"}`)})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range children {
				child := hubtest.WaitForStatus(t, db, id, tasks.Paused)
				if !child.WaitsToStart() || child.Source != tasks.SourceWorkflow || !strings.Contains(parked.Reason, id) {
					t.Fatalf("child = %+v, parent reason = %q", child, parked.Reason)
				}
			}
			if _, err := h.DecideStart(ctx, children[0], tasks.Reject, "needs a different task"); err != nil {
				t.Fatal(err)
			}
			hubtest.AwaitMaintenance()
			hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
			if _, err := h.DecideStart(ctx, children[1], tasks.Approve, ""); err != nil {
				t.Fatal(err)
			}
			ended := hubtest.WaitForStatus(t, db, parent.ID, tt.want)
			hubtest.WaitForStatus(t, db, unrelated.ID, tasks.Paused)
			if tt.want == tasks.Failed {
				if !strings.Contains(ended.Reason, "sent_task_failed: 1 of 2") || !strings.Contains(ended.Reason, children[0]) {
					t.Fatalf("reason = %q", ended.Reason)
				}
			} else {
				answer := sendResult(t, db, parent.ID)
				if !strings.Contains(answer, `"failed":1`) || !strings.Contains(answer, `"ok":false`) || !strings.Contains(answer, "Child finished.") {
					t.Fatalf("handoff = %s", answer)
				}
			}
			if events, err := db.Events(ctx, parent.ID, tasks.Mailbox, tasks.CoordinatorWoken); err != nil || len(events) != 0 {
				t.Fatalf("coordinator events = %+v, %v", events, err)
			}
		})
	}
}

func TestWorkflowSendCancellation(t *testing.T) {
	for _, tt := range []struct {
		name, options string
		cancelChild   bool
	}{
		{"cancel from parent", "", false},
		{"cancel from child", "", true},
		{"leave unwaited children", `,"wait":false`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			h, parent := sendHub(t, db, `{"tasks":[{"text":"first"}]}`, tt.options, "")
			if err := h.SetStartApproval(ctx, true); err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			if tt.options != "" {
				hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
				children := sentChildren(t, db, parent.ID, 1)
				hubtest.WaitForStatus(t, db, children[0], tasks.Paused)
				_ = h.Cancel(ctx, parent.ID) // The parent has already ended.
				hubtest.WaitForStatus(t, db, children[0], tasks.Paused)
				got := sendResult(t, db, parent.ID)
				if strings.Contains(got, "status") || !strings.Contains(got, `"total":1`) {
					t.Fatalf("async handoff = %s", got)
				}
				return
			}
			hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
			children := sentChildren(t, db, parent.ID, 1)
			id := parent.ID
			if tt.cancelChild {
				id = children[0]
			}
			if err := h.Cancel(ctx, id); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, children[0], tasks.Cancelled)
			want := tasks.Cancelled
			if tt.cancelChild {
				want = tasks.Failed
			}
			hubtest.WaitForStatus(t, db, parent.ID, want)
		})
	}
}

func TestWorkflowSendRejectsWholeInvalidBatchAndAcceptsEmpty(t *testing.T) {
	for _, tt := range []struct {
		name, list, rails string
		status            tasks.Status
		reason            string
	}{
		{"empty", `{"tasks":[]}`, "", tasks.Succeeded, ""},
		{"over limit", `{"tasks":[{"text":"a"},{"text":"b"},{"text":"c"},{"text":"d"}]}`, "", tasks.Failed, "max_items"},
		{"invalid second input", `{"tasks":[{"text":"first"},{"text":"more than eight"}]}`, "", tasks.Failed, "item 2"},
		{"over budget", twoTasks, `,"rails":{"budgets":{"children_per_objective":1}}`, tasks.Failed, "children_per_objective"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := hubtest.OpenStore(t)
			h, parent := sendHub(t, db, tt.list, "", tt.rails)
			hubtest.StartHub(t, h)
			ended := hubtest.WaitForStatus(t, db, parent.ID, tt.status)
			if !strings.Contains(ended.Reason, tt.reason) {
				t.Fatalf("reason = %q", ended.Reason)
			}
			sentChildren(t, db, parent.ID, 0)
			if tt.status == tasks.Succeeded && !strings.Contains(sendResult(t, db, parent.ID), `"ok":true`) {
				t.Fatal("empty send did not succeed")
			}
		})
	}
}

// cancelStore calls cancel in place of the first Cancel.
type cancelStore struct {
	storage.Store
	calls  atomic.Int32
	cancel func(ctx context.Context, id string) error
}

func (s *cancelStore) Cancel(ctx context.Context, id string) error {
	if s.calls.Add(1) == 1 {
		return s.cancel(ctx, id)
	}
	return s.Store.Cancel(ctx, id)
}

func TestWorkflowSendCancelCanBeRepeated(t *testing.T) {
	for _, tt := range []struct {
		name string
		// ends says that the first cancel works and then its request is gone.
		ends bool
	}{{"one child was not cancelled", false}, {"the request ended", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := hubtest.OpenStore(t)
			request, end := context.WithCancel(t.Context())
			defer end()
			store := &cancelStore{Store: db}
			store.cancel = func(ctx context.Context, id string) error {
				if !tt.ends {
					return errors.New("database or disk is full")
				}
				defer end()
				return db.Cancel(ctx, id)
			}
			h, parent := sendHub(t, store, twoTasks, "", "")
			if err := h.SetStartApproval(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
			children := sentChildren(t, db, parent.ID, 2)
			first := h.Cancel(request, parent.ID)
			if err := h.Cancel(t.Context(), parent.ID); err != nil {
				t.Errorf("second cancel = %v, after %v", err, first)
			}
			for _, id := range append(children, parent.ID) {
				hubtest.WaitForStatus(t, db, id, tasks.Cancelled)
			}
		})
	}
}

func TestWorkflowSendAdoptsNoForeignTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h, parent := sendHub(t, db, twoTasks, "", "")
	inputs := json.RawMessage(`{"summary":"first"}`)
	signature := evidence.Digest([]any{"child", "repo", inputs})
	key := "child/" + parent.ID + "/" + signature[:40]
	if task, _, err := h.Submit(ctx, storage.Request{Workflow: "child", Project: "repo", Inputs: inputs, Key: key}); err == nil {
		t.Errorf("task %s took the key %s", task.ID, key)
	}
	// An older daemon may have accepted it.
	foreign, err := db.Submit(ctx, parent.Revision, storage.Request{Workflow: "child", Project: "repo", Inputs: inputs, Key: key, Signature: signature})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, foreign.ID, tasks.Succeeded)
	waitForEnd(t, db, parent.ID)
	events, err := db.Events(ctx, parent.ID, tasks.TasksSent)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if strings.Contains(string(event.Data), foreign.ID) {
			t.Errorf("the parent took the task %s of somebody else: %s", foreign.ID, event.Data)
		}
	}
}

// A list that the step accepts has to reach the children.
func TestWorkflowSendTakesALongListOrSaysWhy(t *testing.T) {
	const limit = 65536
	for _, tt := range []struct{ name, unit string }{{"letters", "a"}, {"quotes", `\"`}, {"letters of two bytes", "é"}} {
		for _, spare := range []int{0, 200, 2000} {
			t.Run(fmt.Sprintf("%s, %d bytes below the limit", tt.name, spare), func(t *testing.T) {
				t.Parallel()
				const before, after = `{"tasks":[{"text":"`, `"}]}`
				list := before + strings.Repeat(tt.unit, (limit-spare-len(before)-len(after))/len(tt.unit)) + after
				db := hubtest.OpenStore(t)
				h, parent := sendHubUpTo(t, db, list, "", "", limit)
				hubtest.StartHub(t, h)
				ended := waitForEnd(t, db, parent.ID)
				switch {
				case ended.Status == tasks.Succeeded:
					sentChildren(t, db, parent.ID, 1)
				case !strings.HasPrefix(ended.Reason, "handoff"):
					t.Errorf("task ended %s: %q, want a success or a refused handoff", ended.Status, ended.Reason)
				default:
					sentChildren(t, db, parent.ID, 0)
				}
			})
		}
	}
}

func waitForEnd(t *testing.T, db storage.Reader, id string) tasks.Task {
	t.Helper()
	for deadline := time.Now().Add(hubtest.Wait); ; time.Sleep(time.Millisecond) {
		task, err := db.Get(t.Context(), id)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("task = %+v, %v, want its end", task, err)
		}
		if task.Status.Terminal() {
			return task
		}
	}
}

type pauseAfterFirstSend struct {
	storage.Store
	once sync.Once
}

func (p *pauseAfterFirstSend) Submit(ctx context.Context, rev string, req storage.Request) (tasks.Task, error) {
	child, err := p.Store.Submit(ctx, rev, req)
	if err == nil && child.Source == tasks.SourceWorkflow {
		p.once.Do(func() { err = p.SetAutonomy(ctx, true, storage.Autonomy{By: "test"}) })
	}
	return child, err
}

func TestWorkflowSendPausesBetweenAdmissions(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	h, parent := sendHub(t, &pauseAfterFirstSend{Store: db}, twoTasks, "", "")
	hubtest.StartHub(t, h)
	parked := hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	if !strings.Contains(parked.Reason, "resume sending") {
		t.Fatalf("reason = %q", parked.Reason)
	}
	sentChildren(t, db, parent.ID, 1)
	if err := h.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
	sentChildren(t, db, parent.ID, 2)
}

// killPoint is a moment of a step that starts other tasks and waits for them.
type killPoint int

const (
	beforeSending killPoint = iota // the step began, and nothing says so
	sending                        // it is recorded that the step sends
	firstSent                      // one child exists
	allSent                        // every child exists, and nothing says which
	batchKept                      // the children are on record and the parent still runs
	parked                         // no child ended
	parkedLate                     // the children ended before the parent parked
	beforeWake                     // the last child ended
	woken                          // the parent may go on
	computed                       // the result is ready and not on record
)

// killPoints has the name of each point and how many children of the round exist then.
var killPoints = []struct {
	name string
	at   killPoint
	sent int
}{
	{"before sending", beforeSending, 0},
	{"sending", sending, 0},
	{"after one child", firstSent, 1},
	{"after every child", allSent, 2},
	{"before parking", batchKept, 2},
	{"parked", parked, 2},
	{"parked after the children ended", parkedLate, 2},
	{"before the wake", beforeWake, 2},
	{"after the wake", woken, 2},
	{"before the result is recorded", computed, 2},
}

// daemonStore is the store of a daemon that dies at one moment. The database
// closes then, so nothing that the daemon still does is kept.
type daemonStore struct {
	*sqlite.Store
	at    killPoint
	armed atomic.Bool
	// dies says that armed was set, also once the daemon died.
	dies atomic.Bool
	last func() error // what a person does right before
	stop context.CancelFunc
	// held starts no task until a person did something.
	held atomic.Bool
	// cutCancel lets one task be cancelled and no other.
	cutCancel bool
	cancels   atomic.Int32
}

var errKilled = errors.New("the daemon was killed")

func (s *daemonStore) reach(at killPoint) error {
	if at != s.at || !s.armed.CompareAndSwap(true, false) {
		return nil
	}
	err := errors.Join(errKilled, s.last(), s.Close())
	s.stop()
	return err
}

func (s *daemonStore) Claim(ctx context.Context, retiring ...string) (tasks.Task, error) {
	if s.held.Load() {
		return tasks.Task{}, storage.ErrNotFound
	}
	return s.Store.Claim(ctx, retiring...)
}

func (s *daemonStore) Cancel(ctx context.Context, id string) error {
	if s.cancels.Add(1) > 1 && s.cutCancel {
		return errKilled
	}
	return s.Store.Cancel(ctx, id)
}

func (s *daemonStore) RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error {
	is := func(kind tasks.EventKind) bool { return len(events) == 1 && events[0].Kind == kind }
	if is(tasks.WorkflowSending) {
		if err := s.reach(beforeSending); err != nil {
			return err
		}
	}
	if is(tasks.TasksSent) {
		if err := s.reach(allSent); err != nil {
			return err
		}
	}
	err := s.Store.RecordAgentEvents(ctx, id, attempt, events)
	if err == nil && is(tasks.WorkflowSending) {
		err = s.reach(sending)
	}
	return err
}

func (s *daemonStore) Submit(ctx context.Context, revision string, req storage.Request) (tasks.Task, error) {
	child, err := s.Store.Submit(ctx, revision, req)
	if err == nil && child.Source == tasks.SourceWorkflow {
		err = s.reach(firstSent)
	}
	return child, err
}

func (s *daemonStore) ParkSend(ctx context.Context, id, attempt string, sent []string, usage ...storage.StepUsage) error {
	if err := s.reach(batchKept); err != nil {
		return err
	}
	for i := 0; s.at == parkedLate && s.armed.Load() && i < len(sent); {
		child, err := s.Get(ctx, sent[i])
		if err != nil {
			return err
		}
		if child.Status.Terminal() {
			i++
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	if err := s.Store.ParkSend(ctx, id, attempt, sent, usage...); err != nil {
		return err
	}
	return cmp.Or(s.reach(parked), s.reach(parkedLate))
}

func (s *daemonStore) WakeSend(ctx context.Context, id string) error {
	if err := s.reach(beforeWake); err != nil {
		return err
	}
	if err := s.Store.WakeSend(ctx, id); err != nil {
		return err
	}
	return s.reach(woken)
}

func (s *daemonStore) Advance(ctx context.Context, id, attempt string, completion storage.StepCompletion, usage ...storage.StepUsage) error {
	var data workflows.StepEvidence
	if err := json.Unmarshal(completion.Evidence, &data); err != nil {
		return err
	}
	if data.Step == "work" {
		if err := s.reach(computed); err != nil {
			return err
		}
	}
	return s.Store.Advance(ctx, id, attempt, completion, usage...)
}

// launch is a kind of step that starts tasks and waits for them. Its workflow
// has a step "plan", the step "work" with the given options, and the steps after.
type launch struct {
	workflow string
	// rounds has the titles of the tasks of each round, in the order of the result.
	rounds [2][]string
	// joins says that the work of the tasks goes to the parent.
	joins bool
}

var sendLaunch = launch{
	workflow: `{"projects":["repo"],"inputs":{"note":{"type":"string","max_bytes":8}},"steps":[
    {"id":"plan","type":"agent","profile":"reader","prompt":"Split the request.",
     "output":{"fields":[{"name":"tasks","type":"list","max_items":3,"required":true,"fields":[{"name":"text","type":"string","max_bytes":32,"required":true}]}]}},
    {"id":"work","type":"workflow","workflow":"job","for_each":"plan.tasks","with":{"summary":{"from":"item.text"}}%s}%s]}`,
	// The second round repeats one task, which is not done again.
	rounds: [2][]string{{"job-first", "job-second"}, {"job-third", "job-second", "job-fourth"}},
}

// Its branches start from a change that the parent has not committed.
var parallelLaunch = launch{
	workflow: `{"projects":["repo"],"inputs":{"note":{"type":"string","max_bytes":8}},"steps":[
    {"id":"plan","type":"agent","profile":"writer","allow_empty":true,"prompt":"Split the request."},
    {"id":"work","type":"parallel"%s,"branches":[
     {"name":"job-first","steps":[{"id":"first","type":"agent","profile":"writer","prompt":"Do job-first."}]},
     {"name":"job-second","steps":[{"id":"second","type":"agent","profile":"writer","prompt":"Do job-second."}]}]}%s]}`,
	rounds: [2][]string{{"job-first", "job-second"}, {"job-first", "job-second"}},
	joins:  true,
}

// killCase is what happens around the kill, besides the restart.
type killCase struct {
	name, options string
	want          tasks.Status
	cancelBefore  bool // a person cancels the parent and then the daemon dies
	cancelAfter   bool // a person cancels it as soon as the daemon is back
	autonomy      bool // a person pauses the autonomy before, and resumes it later
	breaks        bool // the second task fails
	again         bool // the daemon dies in the second round of the step
	leaves        bool // the parent does not wait
	clashes       bool // both tasks change the same place
	cutCancel     bool // the daemon dies when the cancel reached one child
	// publish changes the configuration between the two daemons.
	publish *strings.Replacer
	repins  bool // a person then moves the parent to it
	// only has the points of the case, or none for all of them.
	only []killPoint
}

var killCases = []killCase{
	{name: "goes on", want: tasks.Succeeded},
	{name: "cancelled before", want: tasks.Cancelled, cancelBefore: true},
	{name: "cancelled after", want: tasks.Cancelled, cancelAfter: true},
	{name: "autonomy paused", want: tasks.Succeeded, autonomy: true},
	{name: "stops at a failure", want: tasks.Failed, breaks: true},
	{name: "continues after a failure", options: `,"on_failure":"continue"`, want: tasks.Succeeded, breaks: true},
	{name: "second round", want: tasks.Succeeded, again: true},
}

func TestWorkflowSendRecoversFromAKill(t *testing.T) {
	leaves := killCase{name: "does not wait", options: `,"wait":false`, want: tasks.Succeeded, leaves: true}
	testKills(t, sendLaunch, append(slices.Clone(killCases), leaves))
}

// The kill before sending comes after the snapshot of the parent, and the one
// before the result is recorded comes after the join.
func TestParallelRecoversFromAKill(t *testing.T) {
	clash := killCase{name: "conflict", options: `,"on_failure":"continue"`, want: tasks.Failed, clashes: true}
	testKills(t, parallelLaunch, append(slices.Clone(killCases), clash))
}

// A branch belongs to its parent, so a person has to be able to go on from there.
func TestParallelKeepsItsBranches(t *testing.T) {
	early := []killPoint{sending, firstSent, allSent, parked}
	testKills(t, parallelLaunch, []killCase{
		{name: "a branch has other words", want: tasks.Succeeded, only: early, publish: strings.NewReplacer("Do job-second.", "Do job-second with care.")},
		{name: "repinned to another access", want: tasks.Succeeded, only: early, repins: true, publish: strings.NewReplacer(`"access":"edit"`, `"access":"edit_and_run"`)},
		{name: "the budget is smaller than the batch", want: tasks.Succeeded, only: []killPoint{sending, firstSent},
			publish: strings.NewReplacer(`"workflows":`, `"rails":{"budgets":{"children_per_objective":1}},"workflows":`)},
	})
}

func TestParallelRecoversFromAKillDuringACancel(t *testing.T) {
	testKills(t, parallelLaunch, cancelledAgain)
}

// What the step sends is settled when it starts to send.
func TestWorkflowSendKeepsItsBatch(t *testing.T) {
	const jobInputs, with = `"inputs":{"summary":`, `{"from":"item.text"}`
	const newInputs = `"inputs":{"note":{"type":"string","max_bytes":8},"summary":`
	half := []killPoint{firstSent, allSent}
	testKills(t, sendLaunch, []killCase{
		{name: "the other workflow takes one more input", want: tasks.Succeeded, only: half, publish: strings.NewReplacer(jobInputs, newInputs)},
		{name: "repinned to send one more input", want: tasks.Succeeded, only: half, repins: true,
			publish: strings.NewReplacer(jobInputs, newInputs, with, with+`,"note":{"from":"input.note"}`)},
		{name: "the budget is smaller than the batch", want: tasks.Succeeded, only: half,
			publish: strings.NewReplacer(`"workflows":`, `"rails":{"budgets":{"children_per_objective":1}},"workflows":`)},
	})
}

func TestWorkflowSendRecoversFromAKillDuringACancel(t *testing.T) {
	testKills(t, sendLaunch, cancelledAgain)
}

var cancelledAgain = []killCase{{name: "cancelled again", want: tasks.Cancelled, cancelBefore: true, cutCancel: true, cancelAfter: true,
	only: []killPoint{allSent, batchKept, parked}}}

// testKills kills the daemon at each point in each case, over a database file
// and a Git project, and starts another one. No task may be lost or repeated.
func testKills(t *testing.T, l launch, cases []killCase) {
	for _, point := range killPoints {
		for _, tt := range cases {
			if tt.leaves && point.at >= batchKept && point.at < computed {
				continue // the parent does not park
			}
			if tt.cancelBefore && point.at == firstSent {
				continue // a cancel waits until the whole batch is sent
			}
			if tt.want == tasks.Failed && point.at == computed {
				continue // there is no result
			}
			if len(tt.only) > 0 && !slices.Contains(tt.only, point.at) {
				continue
			}
			t.Run(point.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				k := newKillTest(t, l, tt)
				k.kill(point.at, point.sent)
				before := point.sent
				if tt.again {
					before += 2
				}
				sent := sentChildren(t, k.db, k.parent, before)
				k.restart()
				k.check(sent, point.at)
			})
		}
	}
}

// killTest is a parent whose daemon dies.
type killTest struct {
	*testing.T
	launch
	tt          killCase
	root, state string
	config      string
	db          *daemonStore
	hub         *hub.Hub
	parent      string
	started     chan struct{} // the jobs that do not end before the kill
}

func newKillTest(t *testing.T, l launch, tt killCase) *killTest {
	t.Helper()
	k := &killTest{T: t, launch: l, tt: tt, root: hubtest.ParallelRepo(t), state: t.TempDir(), started: make(chan struct{}, 2)}
	k.open()
	gate := ""
	if tt.again || l.joins {
		gate = `,{"id":"gate","type":"approval","of":["work"],"revise":"plan","policy":"always"}`
	}
	k.config = fmt.Sprintf(`{"apiVersion":"goworker/v1","max_slots":3,"projects":{"repo":{"root":%q,"max_parallel":3}},
  "profiles":{"reader":{"adapter":"fake","access":"read_only"},"writer":{"adapter":"fake","access":"edit"}},
  "workflows":{"parent":%s,
   "job":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":32,"required":true}},
    "steps":[{"id":"do","type":"agent","profile":"writer","prompt":"Do the job."}]}}}`, k.root, fmt.Sprintf(l.workflow, tt.options, gate))
	if _, err := k.hub.Publish(t.Context(), []byte(k.config), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := k.hub.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo", Inputs: json.RawMessage(`{"note":"a note"}`)})
	if err != nil {
		t.Fatal(err)
	}
	k.parent = parent.ID
	return k
}

// open is what a daemon does when it starts.
func (k *killTest) open() {
	k.Helper()
	db, err := sqlite.Open(filepath.Join(k.state, "state.sqlite"))
	if err != nil {
		k.Fatal(err)
	}
	k.Cleanup(func() { _ = db.Close() })
	k.db = &daemonStore{Store: db}
	k.hub = hub.New(hub.Deps{Store: k.db, Workspace: gitws.New(), StateDir: k.state, Specs: hubtest.Adapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return k.agent(k.db), nil }})
}

var jobTitle = regexp.MustCompile(`job-[a-z]+`)

// agent plans the work of a round or does one job of it. The jobs do not end
// before a kill that comes earlier.
func (k *killTest) agent(db *daemonStore) hubtest.FuncAgent {
	return func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
		var file, message string
		if strings.Contains(step.Prompt, "Split the request.") {
			titles := k.rounds[0]
			if strings.Contains(step.Prompt, "another round") {
				titles = k.rounds[1]
			}
			var items []map[string]string
			for _, title := range titles {
				items = append(items, map[string]string{"text": title})
			}
			plan, err := json.Marshal(map[string]any{"tasks": items})
			if err != nil {
				return agents.Result{}, err
			}
			message = string(plan)
			if k.joins {
				file, message = "seed", "Planned."
			}
		} else {
			file = jobTitle.FindString(step.Prompt)
			message = "Did " + file + "."
			if db.dies.Load() && (db.at < parkedLate || k.tt.leaves) {
				k.started <- struct{}{}
				<-ctx.Done()
				return agents.Result{}, ctx.Err()
			}
			if k.tt.breaks && file == "job-second" {
				return agents.Result{}, errors.New("job-second is broken")
			}
		}
		if file != "" {
			line := file
			if k.tt.clashes && file != "seed" {
				file = "collision"
			}
			// A job adds a line, so doing it twice shows.
			f, err := os.OpenFile(filepath.Join(step.Workspace, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return agents.Result{}, err
			}
			_, err = fmt.Fprintln(f, line)
			if err := errors.Join(err, f.Close()); err != nil {
				return agents.Result{}, err
			}
		}
		return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
	}
}

// kill runs the daemon until it dies at the point, and opens its state again.
// If the step had started both jobs and none ended, both are running then.
func (k *killTest) kill(at killPoint, sent int) {
	k.Helper()
	ctx, stop := context.WithCancel(k.Context())
	defer stop()
	h, db := k.hub, k.db
	db.at, db.stop, db.cutCancel = at, stop, k.tt.cutCancel
	db.last = func() error {
		if sent == 2 && (at < parkedLate || k.tt.leaves) {
			<-k.started
			<-k.started
		}
		switch {
		case k.tt.cancelBefore:
			return h.Cancel(k.Context(), k.parent)
		case k.tt.autonomy:
			return db.SetAutonomy(k.Context(), true, storage.Autonomy{By: "test"})
		}
		return nil
	}
	db.dies.Store(!k.tt.again)
	db.armed.Store(!k.tt.again)
	hubtest.Quicken(h)
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	if k.tt.again {
		hubtest.WaitForStatus(k.T, db, k.parent, tasks.AwaitingApproval)
		db.dies.Store(true)
		db.armed.Store(true)
		k.decide(tasks.RequestChanges)
	}
	if err := hubtest.ReceiveParallel(k.T, done); err != nil {
		k.Fatal(err)
	}
	k.open()
}

func (k *killTest) decide(decision tasks.Decision) {
	k.Helper()
	gate := hubtest.SoleApproval(k.T, k.db)
	if _, err := k.hub.Decide(k.Context(), gate.ID, gate.Hash, decision, "another round"); err != nil {
		k.Fatal(err)
	}
}

// restart runs the next daemon until the parent ends.
func (k *killTest) restart() {
	k.Helper()
	k.db.held.Store(k.tt.cancelAfter)
	paused := sentChildren(k.T, k.db, k.parent, -1)
	if k.tt.publish != nil {
		active, err := k.db.Active(k.Context())
		if err != nil {
			k.Fatal(err)
		}
		if _, err := k.hub.Publish(k.Context(), []byte(k.tt.publish.Replace(k.config)), active.ID, true); err != nil {
			k.Fatal(err)
		}
	}
	hubtest.StartHub(k.T, k.hub)
	if k.tt.repins {
		k.repin()
	}
	if k.tt.cancelAfter {
		if err := k.hub.Cancel(k.Context(), k.parent); err != nil {
			k.Fatal(err)
		}
		k.db.held.Store(false)
	}
	if k.tt.autonomy {
		for _, id := range paused {
			hubtest.WaitForStatus(k.T, k.db, id, tasks.Succeeded)
		}
		hubtest.AwaitMaintenance()
		if now := sentChildren(k.T, k.db, k.parent, -1); !slices.Equal(now, paused) {
			k.Errorf("children = %v while the autonomy is paused, want %v", now, paused)
		}
		if err := k.hub.ResumeAutonomy(k.Context()); err != nil {
			k.Fatal(err)
		}
	}
	if (k.tt.again || k.joins) && k.tt.want == tasks.Succeeded {
		hubtest.WaitForStatus(k.T, k.db, k.parent, tasks.AwaitingApproval)
		k.decide(tasks.Approve)
	}
	hubtest.WaitForStatus(k.T, k.db, k.parent, k.tt.want)
}

// repin does what a person does until the parent is done: it moves each task
// that stops for the new configuration to it.
func (k *killTest) repin() {
	k.Helper()
	repinned := 0
	for deadline := time.Now().Add(hubtest.Wait); ; time.Sleep(5 * time.Millisecond) {
		parent := k.get(k.parent)
		if parent.Status == tasks.AwaitingApproval || parent.Status.Terminal() {
			break
		}
		if time.Now().After(deadline) {
			k.Fatalf("parent = %+v after %d repins", parent, repinned)
		}
		for _, id := range append(sentChildren(k.T, k.db, k.parent, -1), k.parent) {
			if task := k.get(id); task.Status == tasks.Paused && task.Reason == tasks.PauseConfigChanged {
				if _, err := k.hub.Repin(k.Context(), id); err != nil {
					k.Fatalf("task %s stays paused: %v", id, err)
				}
				repinned++
			}
		}
	}
	if repinned == 0 {
		k.Error("no task stopped for the new configuration")
	}
}

// check looks at everything that the parent left. sent are the children that
// the first daemon had started.
func (k *killTest) check(sent []string, at killPoint) {
	k.Helper()
	ctx := k.Context()
	cancelled := k.tt.want == tasks.Cancelled
	want := 2
	switch {
	case cancelled:
		want = len(sent)
	case k.tt.again:
		want = 4
	}
	children := sentChildren(k.T, k.db, k.parent, want)
	if !slices.Equal(children[:len(sent)], sent) {
		k.Errorf("children = %v, want %v first", children, sent)
	}
	byTitle := make(map[string]tasks.Task)
	var branches []string
	for _, id := range children {
		status := tasks.Succeeded
		if cancelled && at < parkedLate {
			status = tasks.Cancelled
		}
		if k.tt.breaks && jobOf(k.get(id)) == "job-second" {
			status = tasks.Failed
		}
		child := hubtest.WaitForStatus(k.T, k.db, id, status)
		byTitle[jobOf(child)] = child // of the last round
		runs := 0
		if status == tasks.Succeeded {
			runs = 1
			if !k.joins || k.tt.want != tasks.Succeeded { // the joined ones go with the end of the parent
				branches = append(branches, "refs/heads/"+child.Delivery.Branch)
			}
			file := jobOf(child)
			if k.tt.clashes {
				file = "collision"
			}
			if got := k.file(child, file); !k.tt.again && got != jobOf(child) {
				k.Errorf("%s of %s = %q", file, id, got)
			}
		}
		if events, err := k.db.Events(ctx, id, tasks.StepCompleted); err != nil || len(events) != runs {
			k.Errorf("child %s did its step %d times, %v, want %d", id, len(events), err, runs)
		}
		hubtest.WaitForNoFile(k.T, filepath.Join(k.state, "workspaces", id))
	}
	hubtest.WaitForNoFile(k.T, filepath.Join(k.state, "workspaces", k.parent))
	parent := k.get(k.parent)
	if parent.Delivery != nil {
		branches = append(branches, "refs/heads/"+parent.Delivery.Branch)
	}
	if joined := k.joins && k.tt.want == tasks.Succeeded; joined != (parent.Delivery != nil) {
		k.Errorf("delivery of the parent = %+v", parent.Delivery)
	}
	slices.Sort(branches)
	if refs := strings.Fields(hubtest.RecoveryGit(k.T, k.root, "for-each-ref", "--format=%(refname)", "refs/goworker", "refs/heads/goworker")); !slices.Equal(refs, branches) {
		k.Errorf("refs = %v, want %v", refs, branches)
	}
	if k.joins && k.tt.want == tasks.Succeeded {
		k.checkJoined(parent)
	}
	switch k.tt.want {
	case tasks.Failed:
		if k.tt.clashes {
			for _, part := range []string{"branch_conflict:", "collision", byTitle["job-first"].Delivery.Branch, byTitle["job-second"].Delivery.Branch} {
				if !strings.Contains(parent.Reason, part) {
					k.Errorf("reason = %q, want %q in it", parent.Reason, part)
				}
			}
			break
		}
		if reason := "sent_task_failed: 1 of 2 tasks failed (" + byTitle["job-second"].ID + ")"; parent.Reason != reason {
			k.Errorf("reason = %q, want %q", parent.Reason, reason)
		}
	case tasks.Succeeded:
		k.checkResult(byTitle)
	}
	k.checkSlots()
}

func (k *killTest) get(id string) tasks.Task {
	k.Helper()
	task, err := k.db.Get(k.Context(), id)
	if err != nil {
		k.Fatal(err)
	}
	return task
}

// checkJoined looks for the work of each round, once, in the work of the parent.
func (k *killTest) checkJoined(parent tasks.Task) {
	k.Helper()
	times := 1
	if k.tt.again {
		times = 2
	}
	for _, name := range []string{"seed", "job-first", "job-second"} {
		want := strings.TrimSpace(strings.Repeat(name+"\n", times))
		if k.tt.breaks && name == "job-second" {
			if files := hubtest.RecoveryGit(k.T, k.root, "ls-tree", "--name-only", parent.Delivery.Branch); strings.Contains(files, name) {
				k.Errorf("the parent has the work of a failed branch: %s", files)
			}
		} else if got := k.file(parent, name); got != want {
			k.Errorf("%s = %q in the work of the parent, want %q", name, got, want)
		}
	}
}

// jobOf names the job of a child.
func jobOf(child tasks.Task) string { return jobTitle.FindString(child.Workflow + child.Title()) }

// file reads a file of the commit that has the work of a task.
func (k *killTest) file(task tasks.Task, name string) string {
	k.Helper()
	return hubtest.RecoveryGit(k.T, k.root, "show", task.Delivery.Commit+":"+name)
}

// checkResult compares the handoff of the last round with its children.
func (k *killTest) checkResult(byTitle map[string]tasks.Task) {
	k.Helper()
	round := 0
	if k.tt.again {
		round = 1
	}
	events, err := k.db.Events(k.Context(), k.parent, tasks.TasksSent, tasks.StepCompleted)
	if err != nil {
		k.Fatal(err)
	}
	var batches, answers []string
	for _, event := range events {
		var data workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &data); err != nil {
			k.Fatal(err)
		}
		switch {
		case event.Kind == tasks.TasksSent:
			batches = append(batches, string(event.Data))
		case data.Step == "work":
			answers = append(answers, data.Output)
		}
	}
	if len(batches) != round+1 || len(answers) != round+1 {
		k.Fatalf("batches = %v, results = %v, want %d", batches, answers, round+1)
	}
	titles := k.rounds[round]
	var rows []any
	ids := make([]string, 0, len(titles))
	failed := 0
	for _, title := range titles {
		child := byTitle[title]
		ids = append(ids, child.ID)
		row := map[string]any{"id": child.ID, "title": title}
		if !k.tt.leaves {
			row["status"], row["reason"], row["branch"], row["result"] = string(child.Status), child.Reason, "", ""
			if child.Delivery != nil {
				row["branch"], row["result"] = child.Delivery.Branch, "Did "+title+"."
			} else {
				failed++
			}
		}
		if k.joins {
			row["branch_name"] = title
		}
		rows = append(rows, row)
	}
	want := map[string]any{"total": float64(len(rows)), "tasks": rows}
	if !k.tt.leaves {
		want["failed"], want["succeeded"], want["ok"] = float64(failed), float64(len(rows)-failed), failed == 0
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(answers[round]), &got); err != nil {
		k.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		k.Errorf("result = %v, want %v", got, want)
	}
	var batch tasks.SentTasks
	if err := json.Unmarshal([]byte(batches[round]), &batch); err != nil || !slices.Equal(batch.Tasks, ids) {
		k.Errorf("batch = %v, %v, want %v", batch.Tasks, err, ids)
	}
}

// checkSlots fills every slot once more.
func (k *killTest) checkSlots() {
	k.Helper()
	status, err := k.db.HubStatus(k.Context())
	if err != nil || len(status.ActiveTasks) > 0 || status.Queued > 0 || status.Paused || len(status.Held) > 0 {
		k.Fatalf("the hub is not idle: %+v, %v", status, err)
	}
	var next []string
	for _, title := range []string{"job-x", "job-y", "job-z"} {
		task, _, err := k.hub.Submit(k.Context(), storage.Request{Workflow: "job", Project: "repo", Inputs: fmt.Appendf(nil, `{"summary":%q}`, title)})
		if err != nil {
			k.Fatal(err)
		}
		next = append(next, task.ID)
	}
	for _, id := range next {
		hubtest.WaitForStatus(k.T, k.db, id, tasks.Succeeded)
	}
}

// sentChildren returns the tasks that a parent started: want of them, or any number if want is negative.
func sentChildren(t *testing.T, db storage.Reader, id string, want int) []string {
	t.Helper()
	children, err := db.Children(t.Context(), id)
	if err != nil || want >= 0 && len(children) != want {
		t.Fatalf("children of %s = %v, %v, want %d", id, children, err, want)
	}
	return children
}

func sendResult(t *testing.T, db storage.Reader, id string) string {
	t.Helper()
	events, err := db.Events(t.Context(), id, tasks.StepCompleted)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		var data workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.Step == "send" && data.Handoff {
			return data.Output
		}
	}
	t.Fatal("no send handoff")
	return ""
}

type timeoutBoundaryStore struct {
	storage.Store
	authorize func(context.Context, string, string, tasks.Event, ...storage.StepUsage) error
}

func (s timeoutBoundaryStore) RecordTimeoutContinuation(ctx context.Context, id, attempt string, event tasks.Event, usage ...storage.StepUsage) error {
	return s.authorize(ctx, id, attempt, event, usage...)
}

func TestAgentTimeoutContinuations(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, access, reason string
		calls                int
		progress, success    bool
		restart, cancel      bool
		atAuthorization      bool
	}{
		{name: "finishes and runs check", access: "edit", calls: 2, progress: true, success: true},
		{name: "limit", access: "edit", calls: 3, progress: true, reason: "used 2 of 2 automatic retries"},
		{name: "no progress", access: "edit", calls: 2, reason: "The last continuation made no workspace changes"},
		{name: "cancel", access: "edit", calls: 2, cancel: true},
		{name: "cancel before authorization", access: "edit", calls: 1, cancel: true, atAuthorization: true},
		{name: "restart preserves limit and progress", access: "edit", calls: 4, restart: true, progress: true, reason: "The continuation limit was reached"},
		{name: "restart after authorization", access: "edit", calls: 3, restart: true, atAuthorization: true, progress: true, reason: "The continuation limit was reached"},
		{name: "read only", access: "read_only", calls: 2, reason: "used 1 of 1 automatic retries"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := hubtest.OpenStore(t)
			root, stateDir := hubtest.ParallelRepo(t), t.TempDir()
			var checked atomic.Int32
			var probed atomic.Int32
			entered := make(chan struct{}, 1)
			var wrapped storage.Store = db
			if tt.atAuthorization {
				var reached atomic.Bool
				wrapped = timeoutBoundaryStore{Store: db, authorize: func(ctx context.Context, id, attempt string, event tasks.Event, usage ...storage.StepUsage) error {
					first := reached.CompareAndSwap(false, true)
					if first {
						rows, err := db.TaskSteps(ctx, id)
						if err != nil {
							return err
						}
						if len(rows) != 0 {
							return fmt.Errorf("usage was committed before retry authorization: %v", rows)
						}
					}
					if first && tt.cancel {
						// Commit cancellation without notifying the runner.
						if err := db.Cancel(ctx, id); err != nil {
							return err
						}
					}
					err := db.RecordTimeoutContinuation(ctx, id, attempt, event, usage...)
					if first && tt.restart && err == nil {
						entered <- struct{}{}
						<-ctx.Done()
					}
					return err
				}}
			}
			agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: func(_ string, n int, step agents.Step) (fake.Config, error) {
				if n > 0 && tt.access == "edit" {
					if _, err := os.ReadFile(filepath.Join(step.Workspace, "progress.txt")); err != nil {
						return fake.Config{}, fmt.Errorf("read partial work: %w", err)
					}
				}
				if tt.access == "edit" && (n == 0 || tt.progress) {
					if err := os.WriteFile(filepath.Join(step.Workspace, "progress.txt"), []byte(strconv.Itoa(n)), 0o600); err != nil {
						return fake.Config{}, err
					}
				}
				cfg := hubtest.Reply("done", "session", 1)
				cfg.Hang = !tt.success || n == 0
				return cfg, nil
			}}
			newHub := func() *hub.Hub {
				return hub.New(hub.Deps{
					Store: wrapped, StateDir: stateDir, Workspace: gitws.New(), Specs: hubtest.Adapters(),
					ProviderProbes: map[string]func(context.Context) agents.Connection{
						agents.Fake: func(context.Context) agents.Connection {
							probed.Add(1)
							return agents.Connection{Auth: agents.AuthSignedOut}
						},
					},
					NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
						if name == checks.Adapter {
							return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
								checked.Add(1)
								return fake.New(fake.Config{}).Run(ctx, step, sink)
							}), nil
						}
						return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
							return agent.Run(ctx, step, func(event agents.Event) {
								sink(event)
								if !tt.atAuthorization && (tt.restart || tt.cancel) && event.Kind == agents.EventUsage && len(agent.Steps()) == 2 {
									entered <- struct{}{}
								}
							})
						}), nil
					},
				})
			}
			var task tasks.Task
			first := func(t *testing.T) {
				t.Helper()
				h := newHub()
				hubtest.StartHub(t, h)
				config := strings.Replace(hubtest.RunConfig, `"/repo"`, fmt.Sprintf("%q", root), 1)
				config = strings.Replace(config, `"adapter":"fake"`, fmt.Sprintf(`"adapter":"fake","access":%q,"timeout":"1s"`, tt.access), 1)
				if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
					t.Fatal(err)
				}
				task = hubtest.AcceptanceSubmit(t, h)
				if tt.restart || (tt.cancel && !tt.atAuthorization) {
					hubtest.ReceiveParallel(t, entered)
				}
				if tt.restart && tt.atAuthorization {
					rows, err := db.TaskSteps(t.Context(), task.ID)
					if err != nil || len(rows) != 1 {
						t.Fatalf("usage at retry authorization = %v, %v", rows, err)
					}
					events, err := db.Events(t.Context(), task.ID, tasks.AgentError)
					if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"ordinal":1`) {
						t.Fatalf("retry authorization = %v, %v", events, err)
					}
				}
				if tt.cancel && !tt.atAuthorization {
					if err := h.Cancel(t.Context(), task.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tt.restart {
				if !t.Run("before stop", first) {
					return
				}
				hubtest.StartHub(t, newHub())
			} else {
				first(t)
			}
			want := tasks.Failed
			switch {
			case tt.success:
				want = tasks.AwaitingApproval
			case tt.cancel:
				want = tasks.Cancelled
			}
			got := hubtest.WaitForStatus(t, db, task.ID, want)
			if !strings.Contains(got.Reason, tt.reason) || (want == tasks.Failed && !strings.Contains(got.Reason, "Increase the profile timeout or split the task")) {
				t.Errorf("reason = %q", got.Reason)
			}
			calls := agent.Steps()
			if len(calls) != tt.calls {
				t.Fatalf("ran %d invocations, want %d", len(calls), tt.calls)
			}
			for _, call := range calls[1:] {
				if call.Workspace != calls[0].Workspace || call.Session != "" ||
					strings.Contains(call.Prompt, prompts.ContinuePartial) != (tt.access == "edit") {
					t.Errorf("unexpected continuation: %+v", call)
				}
			}
			if tt.restart {
				resumed := 2
				if tt.atAuthorization {
					resumed = 1
				}
				if !strings.HasPrefix(calls[resumed].Prompt, prompts.CutPreamble) {
					t.Errorf("restart prompt = %q", calls[resumed].Prompt)
				}
			}
			if tt.cancel && tt.atAuthorization {
				events, err := db.Events(t.Context(), task.ID, tasks.AgentError)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if strings.Contains(string(event.Data), "timeout_continuation") {
						t.Errorf("retry authorized after cancellation: %s", event.Data)
					}
				}
			}
			if (checked.Load() == 1) != tt.success {
				t.Errorf("check ran %d times", checked.Load())
			}
			if probed.Load() != 0 {
				t.Errorf("agent timeout triggered %d provider probes", probed.Load())
			}
			rows, err := db.TaskSteps(t.Context(), task.ID)
			if err != nil || len(rows) != tt.calls {
				t.Fatalf("recorded %d usage rows, want %d: %v", len(rows), tt.calls, err)
			}
			for _, row := range rows {
				if row.TokensIn == nil || *row.TokensIn != 1 {
					t.Errorf("usage = %+v", row)
				}
			}
		})
	}
}
