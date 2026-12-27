package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
			children := hubtest.SentChildren(t, db, parent.ID, 2)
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
				children := hubtest.SentChildren(t, db, parent.ID, 1)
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
			children := hubtest.SentChildren(t, db, parent.ID, 1)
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
			hubtest.SentChildren(t, db, parent.ID, 0)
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
			children := hubtest.SentChildren(t, db, parent.ID, 2)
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
					hubtest.SentChildren(t, db, parent.ID, 1)
				case !strings.HasPrefix(ended.Reason, "handoff"):
					t.Errorf("task ended %s: %q, want a success or a refused handoff", ended.Status, ended.Reason)
				default:
					hubtest.SentChildren(t, db, parent.ID, 0)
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
	hubtest.SentChildren(t, db, parent.ID, 1)
	if err := h.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
	hubtest.SentChildren(t, db, parent.ID, 2)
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
