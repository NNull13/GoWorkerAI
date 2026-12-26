package execution_test

// These tests describe problems found while reviewing the workflow step. They
// fail on purpose until each one is fixed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// reviewHub runs config with an agent that answers list to "Split the request."
// and a short text to anything else.
func reviewHub(t *testing.T, store storage.Store, config, list string) *hub.Hub {
	t.Helper()
	h := hub.New(hub.Deps{Store: store, Workspace: hubtest.DeliveryWorkspace{}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				message := "Child finished."
				if strings.Contains(step.Prompt, "Split the request.") {
					message = list
				}
				return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
			}), nil
		}})
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return h
}

func republish(t *testing.T, h *hub.Hub, db storage.Reader, config string) {
	t.Helper()
	active, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
}

func waitEnd(t *testing.T, db storage.Reader, id string) tasks.Task {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		task, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status.Terminal() {
			return task
		}
		if time.Now().After(deadline) {
			t.Fatalf("task did not end: %+v", task)
		}
	}
}

const reviewSplit = `{"id":"split","type":"agent","profile":"reader","prompt":"Split the request.",
 "output":{"fields":[{"name":"tasks","type":"list","max_items":50,"required":true,"fields":[{"name":"text","type":"string","max_bytes":2000,"required":true}]}]}}`

// batchConfig is a parent with an optional input that may also exist in the child.
func batchConfig(childInputs, with, rails string) string {
	return fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},
 "profiles":{"reader":{"adapter":"fake","access":"read_only"}},
 "workflows":{
  "parent":{"projects":["repo"],"inputs":{"lang":{"type":"string","max_bytes":8}},"steps":[%s,
   {"id":"send","type":"workflow","workflow":"child","for_each":"split.tasks","with":{"summary":{"from":"item.text"}%s}}]},
  "child":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":2000,"required":true}%s},
   "steps":[{"id":"read","type":"agent","profile":"reader","prompt":"Read the task."}]}}%s}`, reviewSplit, with, childInputs, rails)
}

const threeTasks = `{"tasks":[{"text":"first"},{"text":"second"},{"text":"third"}]}`

// A batch cut in the middle goes on with the configuration that is active then.
func TestReviewPartialBatchAfterPublish(t *testing.T) {
	for _, tt := range []struct{ name, childInputs, with, rails string }{
		{"child declares an input the parent has", `,"lang":{"type":"string","max_bytes":8}`, "", ""},
		{"narrower rail", "", "", `,"rails":{"budgets":{"children_per_objective":2}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			h := reviewHub(t, &pauseAfterFirstSend{Store: db}, batchConfig("", "", ""), threeTasks)
			if err := h.SetStartApproval(ctx, true); err != nil {
				t.Fatal(err)
			}
			parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo", Inputs: json.RawMessage(`{"lang":"es"}`)})
			if err != nil {
				t.Fatal(err)
			}
			hubtest.StartHub(t, h)
			hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
			first := sentChildren(t, db, parent.ID, 1)[0]
			republish(t, h, db, batchConfig(tt.childInputs, tt.with, tt.rails))
			if err := h.ResumeAutonomy(ctx); err != nil {
				t.Fatal(err)
			}
			var sent []tasks.Event
			for deadline := time.Now().Add(5 * time.Second); len(sent) == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				if sent, err = db.Events(ctx, parent.ID, tasks.TasksSent); err != nil {
					t.Fatal(err)
				}
				if p, _ := db.Get(ctx, parent.ID); p.Status.Terminal() {
					break
				}
			}
			hubtest.AwaitMaintenance()
			p, _ := db.Get(ctx, parent.ID)
			children, _ := db.Children(ctx, parent.ID)
			for _, id := range children {
				c, _ := db.Get(ctx, id)
				t.Logf("child %s %s %s", id, c.Status, c.Inputs)
			}
			t.Logf("parent %s %q", p.Status, p.Reason)
			for _, e := range sent {
				t.Logf("sent %s", e.Data)
			}
			c, _ := db.Get(ctx, first)
			if p.Status.Terminal() && !c.Status.Terminal() {
				t.Errorf("parent ended as %s and the child %s it had sent is still %s", p.Status, first, c.Status)
			}
			if len(children) > 3 {
				t.Errorf("3 items gave %d tasks", len(children))
			}
		})
	}
}

// A coordinator that asks for the task that a send step already started.
func TestReviewCoordinatorSharesSentChild(t *testing.T) {
	config := `{"apiVersion":"goworker/v1","max_slots":2,"projects":{"repo":{"root":"/repo","max_parallel":2}},
 "tools":[{"name":"task.submit","kind":"hub","workflows":["child"],"max_children":5}],
 "profiles":{"coord":{"adapter":"fake","tools":["task.submit"]},"worker":{"adapter":"fake"}},
 "workflows":{
  "coordinate":{"projects":["repo"],"steps":[
   {"id":"send","type":"workflow","workflow":"child","wait":false,"with":{"board_id":{"value":"B1"}}},
   {"id":"coordinate","type":"agent","profile":"coord","prompt":"Coordinate.","wake":{"on":["child_finished","child_failed"],"batch":"1s"},
    "output":{"fields":[{"name":"next","type":"string","required":true,"max_bytes":8,"enum":["wait","done"]},{"name":"notes","type":"string","max_bytes":8000}]}}]},
  "child":{"projects":["repo"],"inputs":{"board_id":{"type":"string","max_bytes":32}},"steps":[
   {"id":"review","type":"agent","profile":"worker","prompt":"Review.","output":{"fields":[{"name":"verdict","type":"string","required":true,"max_bytes":16}]}},
   {"id":"ok","type":"approval","of":["review"]}]}}}`
	var child tasks.Task
	turn := func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
		child = submit("B1")
		return "wait", "waiting for B1"
	}
	last := func(*testing.T, string, func(string) tasks.Task) (string, string) { return "done", "" }
	rig := hubtest.NewCoordinatorRigWith(t, config, turn, last)
	parent := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, child.ID, tasks.AwaitingApproval)
	hubtest.AwaitMaintenance()
	p, _ := rig.Db.Get(t.Context(), parent.ID)
	c, _ := rig.Db.Get(t.Context(), child.ID)
	if p.Status != tasks.Waiting {
		t.Errorf("the coordinator said wait for %s (source %s, %s) and its task is %s", c.ID, c.Source, c.Status, p.Status)
	}
}

// A request key that someone else used first.
func TestReviewSendTakesForeignTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := reviewHub(t, db, batchConfig("", "", ""), `{"tasks":[{"text":"first"}]}`)
	if err := h.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	inputs := json.RawMessage(`{"summary":"first"}`)
	sig := evidence.Digest([]any{"child", "repo", inputs})
	foreign, _, err := h.Submit(ctx, storage.Request{Workflow: "child", Project: "repo", Inputs: inputs, Source: "token/ci", Key: "child/t_0002/" + sig[:40]})
	if err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	p := hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	children, _ := db.Children(ctx, parent.ID)
	if len(children) != 1 {
		t.Errorf("parent %s has children %v and waits: %q (task of token/ci: %s)", parent.ID, children, p.Reason, foreign.ID)
	}
}

type failCancel struct {
	storage.Store
	id   atomic.Value
	left atomic.Int32
}

func (f *failCancel) Cancel(ctx context.Context, id string) error {
	if id == f.id.Load() && f.left.Add(-1) >= 0 {
		return errors.New("database or disk is full")
	}
	return f.Store.Cancel(ctx, id)
}

// Asking again must cancel the child that the first request could not.
func TestReviewCancelAgainAfterFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	store := &failCancel{Store: db}
	store.id.Store("")
	h := reviewHub(t, store, batchConfig("", "", ""), threeTasks)
	if err := h.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	children := sentChildren(t, db, parent.ID, 3)
	store.left.Store(1)
	store.id.Store(children[1])
	t.Logf("first cancel: %v", h.Cancel(ctx, parent.ID))
	t.Logf("second cancel: %v", h.Cancel(ctx, parent.ID))
	p, _ := db.Get(ctx, parent.ID)
	c, _ := db.Get(ctx, children[1])
	if !c.Status.Terminal() {
		t.Errorf("parent is %s and its child %s is still %s", p.Status, c.ID, c.Status)
	}
}

// The person closes the window, or the request times out, during a cancel.
type cutCancel struct {
	storage.Store
	cut func()
}

func (c *cutCancel) Cancel(ctx context.Context, id string) error {
	err := c.Store.Cancel(ctx, id)
	if c.cut != nil {
		c.cut()
	}
	return err
}

func TestReviewCancelCutHalfway(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	store := &cutCancel{Store: db}
	h := reviewHub(t, store, batchConfig("", "", ""), threeTasks)
	if err := h.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	children := sentChildren(t, db, parent.ID, 3)
	request, cancel := context.WithCancel(ctx)
	store.cut = cancel
	t.Logf("cancel: %v", h.Cancel(request, parent.ID))
	hubtest.AwaitMaintenance()
	p, _ := db.Get(ctx, parent.ID)
	t.Logf("parent %s", p.Status)
	for _, id := range children {
		c, _ := db.Get(ctx, id)
		t.Logf("child %s %s", id, c.Status)
	}
	if p.Status != tasks.Cancelled {
		t.Errorf("parent is %s", p.Status)
	}
}

// The daemon accepts lists of up to output.max_bytes, 64 KiB at most, and the
// starter template asks for that much.
func TestReviewListWithinItsLimitIsStored(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	var items []map[string]string
	for i := range 40 {
		items = append(items, map[string]string{"text": fmt.Sprintf("%02d %s", i, strings.Repeat("Run \"go test\" in \"cmd\".\n", 50))})
	}
	list, _ := json.Marshal(map[string]any{"tasks": items})
	config := strings.Replace(batchConfig("", "", ""), `"output":{`, `"output":{"max_bytes":65536,`, 1)
	h := reviewHub(t, db, config, string(list))
	parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	if ended := waitEnd(t, db, parent.ID); ended.Status != tasks.Succeeded {
		t.Errorf("list of %d bytes, limit 65536: parent %s %q", len(list), ended.Status, ended.Reason)
	}
}

// A workflow that sends to the one its trigger waits for.
func TestReviewTriggerLoop(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reader":{"adapter":"fake","access":"read_only"}},
 "workflows":{"parent":{"projects":["repo"],"steps":[{"id":"send","type":"workflow","workflow":"child"}]},
  "child":{"projects":["repo"],"steps":[{"id":"read","type":"agent","profile":"reader"}]}},
 "triggers":{"again":{"source":"workflow","project":"repo","after":"child","outcome":"any","target":{"workflow":"parent"}}}}`
	h := reviewHub(t, db, config, "")
	hubtest.StartHub(t, h)
	if _, _, err := h.Submit(t.Context(), storage.Request{Workflow: "parent", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	last := 0
	for range 14 {
		time.Sleep(500 * time.Millisecond)
		all, _ := db.List(t.Context())
		last = len(all)
	}
	all, _ := db.List(t.Context())
	for _, task := range all {
		t.Logf("%s parent=%s %s %s %s %q", task.ID, task.ParentID, task.Workflow, task.Source, task.Status, task.Reason)
	}
	if last > 2 {
		t.Errorf("%d tasks from one request", last)
	}
}

// Writing the default does not change what a step does.
func TestReviewDefaultsKeepAuthority(t *testing.T) {
	for _, option := range []string{`,"wait":true`, `,"on_failure":"stop"`} {
		t.Run(option, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
			config := batchConfig("", "", "")
			if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
				t.Fatal(err)
			}
			active, _ := db.Active(t.Context())
			if _, err := h.Publish(t.Context(), []byte(strings.Replace(config, `"for_each"`, option[1:]+`,"for_each"`, 1)), active.ID, false); err != nil {
				t.Errorf("%v", err)
			}
		})
	}
}

// After a repin, the part of the batch that was already sent is left behind.
func TestReviewRepinInTheMiddleOfABatch(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := reviewHub(t, &pauseAfterFirstSend{Store: db}, batchConfig("", "", ""), threeTasks)
	if err := h.SetStartApproval(ctx, true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo", Inputs: json.RawMessage(`{"lang":"es"}`)})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	extra := `,"lang":{"type":"string","max_bytes":8}`
	republish(t, h, db, batchConfig(extra, `,"lang":{"from":"input.lang"}`, ""))
	if err := h.ResumeAutonomy(ctx); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Paused)
	if _, err := h.Repin(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	waiting := hubtest.WaitForStatus(t, db, parent.ID, tasks.Waiting)
	if children, _ := db.Children(ctx, parent.ID); len(children) != 3 {
		t.Errorf("3 items gave tasks %v, parent %q", children, waiting.Reason)
	}
}

// Publication accepts a send that the target is sure to refuse at run time.
func TestReviewPublishComparesLimits(t *testing.T) {
	item := `{"name":"text","type":"string","max_bytes":2000,"required":true}`
	target := `"summary":{"type":"string","max_bytes":2000,"required":true}`
	for _, tt := range []struct{ name, old, new string }{
		{"the item may be longer than the target takes", target, `"summary":{"type":"string","max_bytes":10,"required":true}`},
		{"the item is optional and the target requires it", item, `{"name":"text","type":"string","max_bytes":2000}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters(), StateDir: t.TempDir()})
			config := strings.Replace(batchConfig("", "", ""), tt.old, tt.new, 1)
			if _, err := h.Publish(t.Context(), []byte(config), "none", true); err == nil {
				t.Error("published")
			}
		})
	}
}
