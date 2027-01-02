package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	mailtool "github.com/NNull13/GoWorkerAI/v2/internal/tools/mail"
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

func TestWorkflowSendContinuesWithFailedChildReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	const lastMessage = "The child could not finish.\n[status] exit status 0"
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.MemoWorkspace{}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				cfg := fake.Config{Message: "The child started."}
				if strings.Contains(step.Prompt, "Try to finish.") {
					cfg.Message, cfg.ExitCode = lastMessage, 1
				}
				return fake.New(cfg).Run(ctx, step, sink)
			}), nil
		},
	})
	const config = `{
	  "apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},
	  "profiles":{"reader":{"adapter":"fake","access":"read_only"}},
	  "workflows":{
	    "parent":{"projects":["repo"],"steps":[
	      {"id":"send","type":"workflow","workflow":"child","on_failure":"continue"}]},
	    "child":{"projects":["repo"],"steps":[
	      {"id":"read","type":"agent","profile":"reader","prompt":"Start reading."},
	      {"id":"finish","type":"agent","profile":"reader","prompt":"Try to finish."}]}
	  }}`
	if _, err := h.Publish(ctx, []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, parent.ID, tasks.Succeeded)
	var handoff struct {
		Status tasks.Status `json:"status"`
		Result string       `json:"result"`
	}
	if err := json.Unmarshal([]byte(sendResult(t, db, parent.ID)), &handoff); err != nil {
		t.Fatal(err)
	}
	if handoff.Status != tasks.Failed || handoff.Result != lastMessage {
		t.Fatalf("handoff = %+v, want failed child with result %q", handoff, lastMessage)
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

func TestAgentReplyReachesMailAndWorkflowTrigger(t *testing.T) {
	const reply = "Hello, Ana.\n[claude] result: success\n[status] exit status 0"
	cli := filepath.Join(t.TempDir(), "claude")
	clitest.Write(t, cli, fmt.Sprintf("cat >/dev/null\nprintf '%%s\\n' '%s'",
		fmt.Sprintf(`{"type":"result","subtype":"success","result":%q}`, reply)))
	mailBody := make(chan string, 1)
	db := hubtest.OpenStore(t)
	root := hubtest.ParallelRepo(t)
	h := hub.New(hub.Deps{
		Store: db, Workspace: gitws.New(), StateDir: t.TempDir(),
		Specs: append(hubtest.Adapters(), manifest.Adapter{Name: claude.Name, Policies: claude.Policies()}),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == claude.Name {
				return claude.New(cli)
			}
			return fake.New(fake.Config{}), nil
		},
		BrokerFactory: func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker {
			runner := &mailtool.Runner{
				Secrets: func(string) (string, error) { return "test", nil },
				Dial: func(context.Context, string) (net.Conn, error) {
					client, server := net.Pipe()
					go receiveReplyMail(t, server, mailBody)
					return client, nil
				},
			}
			return tools.New(c, map[string]tools.Runner{"mail": runner}, a)
		},
	})
	config := fmt.Appendf(nil, `{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
		"profiles":{"writer":{"adapter":"claude","access":"read_only"},"reader":{"adapter":"fake","access":"read_only"}},
		"tools":[{"name":"mail","kind":"mail","address":"team@example.com","server":"localhost:465","credential":"secret:test","recipients":["ana@example.com"],"effect":false}],
		"workflows":{
			"send":{"projects":["repo"],"steps":[
				{"id":"write","type":"agent","profile":"writer","prompt":"Write a reply."},
				{"id":"send","type":"action","action":"mail","approval":"never","with":{
					"to":{"value":"ana@example.com"},"subject":{"value":"Update"},"body":{"from":"write"}}}]},
			"followup":{"projects":["repo"],"inputs":{"text":{"type":"string","max_bytes":300}},
				"steps":[{"id":"read","type":"agent","profile":"reader"}]}},
		"triggers":{"after_mail":{"source":"workflow","project":"repo","after":"send",
			"target":{"workflow":"followup","inputs":{"text":"{{.result}} / {{.reason}}"}}}}}`, root)
	if _, err := h.Publish(t.Context(), config, "none", true); err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "send", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	done := hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
	if done.Reason != "" {
		t.Fatalf("successful task reason = %q", done.Reason)
	}
	select {
	case got := <-mailBody:
		if got != reply {
			t.Fatalf("mail body = %q, want %q", got, reply)
		}
	case <-time.After(hubtest.Wait):
		t.Fatal("mail did not arrive")
	}
	var followup tasks.Task
	deadline := time.Now().Add(hubtest.Wait)
	for followup.ID == "" && time.Now().Before(deadline) {
		hubtest.PollTimes(t, h, 1)
		items, err := db.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Workflow == "followup" {
				followup = item
				break
			}
		}
		if followup.ID == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if followup.ID == "" {
		t.Fatal("workflow trigger did not start a follow-up")
	}
	var inputs map[string]string
	if err := json.Unmarshal(followup.Inputs, &inputs); err != nil || inputs["text"] != reply+" / " {
		t.Fatalf("trigger inputs = %s, %v", followup.Inputs, err)
	}
	next := hubtest.WaitForStatus(t, db, followup.ID, tasks.Succeeded)
	if next.Reason != "" || next.Delivery != nil {
		t.Fatalf("unchanged task reason = %q, delivery = %+v", next.Reason, next.Delivery)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.StepCompleted)
	if err != nil || len(events) != 2 {
		t.Fatalf("audit events = %+v, %v", events, err)
	}
	var recorded workflows.StepEvidence
	if err := json.Unmarshal(events[0].Data, &recorded); err != nil {
		t.Fatal(err)
	}
	if want := reply + "\n[claude] result: success\n[status] exit status 0"; recorded.Output != want {
		t.Fatalf("audit output = %q, want %q", recorded.Output, want)
	}
}

func receiveReplyMail(t *testing.T, conn net.Conn, body chan<- string) {
	t.Helper()
	defer func() { _ = conn.Close() }()
	defer close(body)
	server := textproto.NewConn(conn)
	_ = server.PrintfLine("220 localhost")
	for {
		line, err := server.ReadLine()
		if err != nil {
			return
		}
		switch verb, _, _ := strings.Cut(line, " "); verb {
		case "EHLO":
			_ = server.PrintfLine("250-localhost\r\n250 AUTH PLAIN")
		case "AUTH":
			_ = server.PrintfLine("235 ok")
		case "DATA":
			_ = server.PrintfLine("354 go")
			message, err := mail.ReadMessage(server.DotReader())
			if err != nil {
				t.Error(err)
				return
			}
			text, err := io.ReadAll(quotedprintable.NewReader(message.Body))
			if err != nil {
				t.Error(err)
				return
			}
			body <- strings.TrimSuffix(string(text), "\n")
			_ = server.PrintfLine("250 ok")
		case "QUIT":
			_ = server.PrintfLine("221 bye")
			return
		default:
			_ = server.PrintfLine("250 ok")
		}
	}
}

func TestReadOnlyAgentWorkspace(t *testing.T) {
	const (
		implement = `{"id":"implement","type":"agent","profile":"writer"},`
		review    = `{"id":"review","type":"agent","profile":"reader"}`
		parallel  = `{"id":"parallel","type":"parallel","on_failure":"continue","branches":[
			{"name":"reader","steps":[` + review + `]},
			{"name":"peer","steps":[{"id":"follow-up","type":"agent","profile":"reader","prompt":"Follow-up."}]}]}`
	)
	for _, tt := range []struct {
		name, steps                      string
		write, ignored, parallel, resume bool
		want                             tasks.Status
	}{
		{name: "single step writes", steps: review, write: true, want: tasks.Failed},
		{name: "reviewer writes", steps: implement + review, write: true, want: tasks.Failed},
		{name: "reviewer does not write", steps: implement + review, want: tasks.Succeeded},
		{name: "reviewer writes only ignored files", steps: implement + review, ignored: true, want: tasks.Succeeded},
		{name: "parallel reviewer writes", steps: implement + parallel, write: true, parallel: true, want: tasks.Succeeded},
		{name: "resuming a cut reader", steps: review, resume: true, want: tasks.Failed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			project := hubtest.ParallelRepo(t)
			write := func(dir, file, content string) error {
				return os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o600)
			}
			if err := write(project, ".gitignore", "ignored"); err != nil {
				t.Fatal(err)
			}
			if err := write(project, "tracked", "base"); err != nil {
				t.Fatal(err)
			}
			hubtest.RecoveryGit(t, project, "add", ".")
			hubtest.RecoveryGit(t, project, "commit", "-qm", "seed")
			config := fmt.Appendf(nil, `{
				"apiVersion":"goworker/v1","max_slots":3,
				"projects":{"repo":{"root":%q,"max_parallel":3}},
				"profiles":{"reader":{"adapter":"fake","access":"read_only"},"writer":{"adapter":"fake","access":"edit"}},
				"workflows":{"demo":{"projects":["repo"],"steps":[%s]}}}`, project, tt.steps)
			db, ws := hubtest.OpenStore(t), gitws.New()
			h := hub.New(hub.Deps{Store: db, Workspace: ws, Specs: hubtest.Adapters(), StateDir: t.TempDir(),
				NewAgent: func(string, agents.Options) (agents.Agent, error) {
					return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
						var err error
						switch {
						case tt.resume:
							t.Error("the interrupted reader must be checked before relaunch")
						case step.Access == "edit":
							err = errors.Join(write(step.Workspace, "tracked", "implemented"), write(step.Workspace, "added", "prior work"))
						case tt.write && !strings.Contains(step.Prompt, "Follow-up."):
							err = errors.Join(os.Remove(filepath.Join(step.Workspace, "tracked")), write(step.Workspace, "intrusion", "review edit"))
							if tt.steps == implement+review {
								err = errors.Join(err, write(step.Workspace, "added", "overwritten"))
							}
						case tt.ignored:
							err = write(step.Workspace, "ignored", "cache")
						}
						if err != nil {
							return agents.Result{}, err
						}
						return fake.New(fake.Config{Message: "done"}).Run(ctx, step, sink)
					}), nil
				}})
			if _, err := h.Publish(ctx, config, "none", true); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			artifacts := h.Runner.Files.TaskArtifacts(task.ID)
			if tt.resume {
				// Recover an orphan whose daemon stopped before it recorded the step's outcome.
				if _, err := db.Claim(ctx); err != nil {
					t.Fatal(err)
				}
				path := h.Runner.Files.Workspace(task.ID)
				if _, err := ws.Ensure(ctx, project, path, "", ""); err != nil {
					t.Fatal(err)
				}
				base, err := ws.Base(ctx, project, path, artifacts)
				if err != nil {
					t.Fatal(err)
				}
				if err := ws.BeginReadOnly(ctx, project, path, artifacts, base, "review"); err != nil {
					t.Fatal(err)
				}
				if err := write(path, "intrusion", "review edit"); err != nil {
					t.Fatal(err)
				}
			}
			hubtest.StartHub(t, h)
			result := hubtest.WaitForStatus(t, db, task.ID, tt.want)
			if tt.parallel {
				for _, id := range hubtest.SentChildren(t, db, task.ID, 2) {
					child, err := db.Get(ctx, id)
					if err != nil {
						t.Fatal(err)
					}
					if name, _ := child.Branch(); name == "reader" {
						assertReadOnlyFailure(t, child, "intrusion", "tracked")
					}
				}
			}
			if tt.want == tasks.Succeeded {
				if result.Delivery == nil {
					t.Fatal("missing writer delivery")
				}
				paths := hubtest.RecoveryGit(t, project, "ls-tree", "--name-only", result.Delivery.Commit)
				if paths != ".gitignore\nadded\ntracked" {
					t.Fatalf("delivered paths = %q", paths)
				}
				if got := hubtest.RecoveryGit(t, project, "show", result.Delivery.Commit+":tracked"); got != "implemented" {
					t.Fatalf("delivered content = %q", got)
				}
				return
			}
			assertReadOnlyFailure(t, result, "intrusion")
			if tt.write {
				assertReadOnlyFailure(t, result, "tracked")
			}
			patch, err := os.ReadFile(filepath.Join(artifacts, "partial-work.diff"))
			if tt.steps == review {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected partial work %q, error = %v", patch, err)
				}
			} else if err != nil || !strings.Contains(string(patch), "+implemented") ||
				!strings.Contains(string(patch), "+prior work") || strings.Contains(string(patch), "overwritten") ||
				strings.Contains(string(patch), "intrusion") {
				t.Fatalf("partial work = %q, error = %v", patch, err)
			}
		})
	}
}

func assertReadOnlyFailure(t *testing.T, task tasks.Task, files ...string) {
	t.Helper()
	if task.Status != tasks.Failed || task.Delivery != nil || !strings.HasPrefix(task.Reason, "read_only_changed: step review ") {
		t.Fatalf("status = %s, delivery = %v, reason = %q", task.Status, task.Delivery, task.Reason)
	}
	for _, file := range files {
		if !strings.Contains(task.Reason, fmt.Sprintf("%q", file)) {
			t.Errorf("reason %q is missing %q", task.Reason, file)
		}
	}
}
