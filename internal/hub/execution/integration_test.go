package execution_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const twoTasks = `{"tasks":[{"text":"first"},{"text":"second"},{"text":"first"}]}`

func sendHub(t *testing.T, store storage.Store, list, settings, rails string) (*hub.Hub, tasks.Task) {
	t.Helper()
	config := fmt.Sprintf(`{
  "apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},
  "profiles":{"reader":{"adapter":"fake","access":"read_only"}},
  "workflows":{
   "parent":{"projects":["repo"],"steps":[
    {"id":"split","type":"agent","profile":"reader","prompt":"Split the request.",
     "output":{"fields":[{"name":"tasks","type":"list","max_items":3,"required":true,"fields":[{"name":"text","type":"string","max_bytes":32,"required":true}]}]}},
    {"id":"send","type":"workflow","workflow":"child","for_each":"split.tasks","with":{"summary":{"from":"item.text"}}%s}]},
   "child":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":8,"required":true}},
     "steps":[{"id":"read","type":"agent","profile":"reader","prompt":"Read the task."}]}
  }%s}`, settings, rails)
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

func TestWorkflowSendRecoversAtEachDurableBoundary(t *testing.T) {
	for _, point := range []string{"between submits", "after all submits", "after batch event", "while parked", "children end before park", "after wake"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			options := ""
			if point == "children end before park" {
				options = `,"on_failure":"continue"`
			}
			h, parent := sendHub(t, db, twoTasks, options, "")
			if point == "children end before park" {
				if err := h.SetStartApproval(ctx, true); err != nil {
					t.Fatal(err)
				}
			}
			running, err := db.Claim(ctx)
			if err != nil || running.ID != parent.ID {
				t.Fatalf("claim = %+v, %v", running, err)
			}
			split, err := json.Marshal(workflows.StepEvidence{Step: "split", Handoff: true, Output: twoTasks})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Advance(ctx, parent.ID, running.AttemptID, storage.StepCompletion{Evidence: split}); err != nil {
				t.Fatal(err)
			}
			if err := db.RecordAgentEvents(ctx, parent.ID, running.AttemptID, []tasks.Event{{Step: 1, Kind: tasks.WorkflowSending, Data: json.RawMessage(`{"step":"send"}`)}}); err != nil {
				t.Fatal(err)
			}

			titles := []string{"first", "second"}
			if point == "between submits" {
				titles = titles[:1]
			}
			var ids []string
			for _, title := range titles {
				child, _, err := h.Submit(ctx, storage.Request{Workflow: "child", Project: "repo", Source: tasks.SourceWorkflow,
					ParentTaskID: parent.ID, ParentAttempt: running.AttemptID, WaitForChild: true, Inputs: fmt.Appendf(nil, `{"summary":%q}`, title)})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, child.ID)
			}
			if len(ids) == 2 && point != "after all submits" {
				data, err := json.Marshal(tasks.SentTasks{Step: "send", Wait: true, Tasks: ids})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.RecordAgentEvents(ctx, parent.ID, running.AttemptID, []tasks.Event{{Step: 1, Kind: tasks.TasksSent, Data: data}}); err != nil {
					t.Fatal(err)
				}
			}
			if point == "children end before park" {
				for _, id := range ids {
					if _, err := h.DecideStart(ctx, id, tasks.Reject, "test rejection"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if point == "while parked" || point == "after wake" || point == "children end before park" {
				if err := db.ParkSend(ctx, parent.ID, running.AttemptID, ids); err != nil {
					t.Fatal(err)
				}
			}
			if point == "after wake" {
				for _, id := range ids {
					claimed, err := db.Claim(ctx)
					if err != nil || claimed.ID != id {
						t.Fatalf("child claim = %+v, %v", claimed, err)
					}
					if err := db.Finish(ctx, id, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.WakeSend(ctx, parent.ID); err != nil {
					t.Fatal(err)
				}
			}
			// Start the scheduler over the state a killed daemon left behind.
			hubtest.StartHub(t, h)
			hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
			children := sentChildren(t, db, parent.ID, 2)
			if !slices.Equal(children[:len(ids)], ids) {
				t.Fatalf("children = %v, old IDs = %v", children, ids)
			}
			events, err := db.Events(ctx, parent.ID, tasks.TasksSent)
			if err != nil || len(events) != 1 {
				t.Fatalf("tasks_sent events = %+v, %v", events, err)
			}
		})
	}
}

func sentChildren(t *testing.T, db storage.Reader, id string, want int) []string {
	t.Helper()
	children, err := db.Children(t.Context(), id)
	if err != nil || len(children) != want {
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
		var evidence workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &evidence); err != nil {
			t.Fatal(err)
		}
		if evidence.Step == "send" && evidence.Handoff {
			return evidence.Output
		}
	}
	t.Fatal("no send handoff")
	return ""
}
