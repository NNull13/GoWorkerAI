package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const sendCode = "package tool\n\ntype Input struct {\n\tTo string `json:\"to\"`\n}\n\ntype Output struct {\n\tID string `json:\"id\"`\n}\n\nfunc Run(in Input) (Output, error) { return Output{ID: in.To}, nil }\n"

// toolHub runs a workflow that writes, sends with a tool and tells an agent.
type toolHub struct {
	*hub.Hub
	db  *sqlite.Store
	dir string
	// kind is the one of the tool that it answers for.
	kind string

	mu      sync.Mutex
	inputs  []string
	prompts map[string]string
	answer  func(context.Context) ([]byte, error)
}

func (h *toolHub) Run(ctx context.Context, _ string, _ workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	h.mu.Lock()
	h.inputs = append(h.inputs, string(input))
	h.mu.Unlock()
	out, err := h.answer(ctx)
	return out, false, err
}

func (*toolHub) Close(string) {}

func (h *toolHub) used() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.inputs...)
}

// open starts the hub over its state and returns how to stop it.
func (h *toolHub) open(t *testing.T) (stop func()) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(h.dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	h.db = db
	h.Hub = hub.New(hub.Deps{Store: db, Workspace: hubtest.MemoWorkspace{}, StateDir: h.dir, Specs: hubtest.Adapters(),
		BrokerFactory: func(c workflows.Catalog, a tools.Auditor, _ tasks.Task) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{h.kind: h}, a)
		},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.AgentFunc(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.prompts[strings.TrimSuffix(filepath.Base(step.LogPath), ".log")] = step.Prompt
				return agents.Result{Message: "Hello, Ana.", Output: "Hello, Ana."}, nil
			}), nil
		},
	})
	hubtest.Quicken(h.Hub)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Hub.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run hub: %v", err)
		}
		_ = db.Close()
	})
	t.Cleanup(stop)
	<-h.Ready()
	return stop
}

func newToolHub(t *testing.T, onFailure string, answer func(context.Context) ([]byte, error)) (h *toolHub, stop func()) {
	t.Helper()
	h = &toolHub{dir: t.TempDir(), kind: "code", prompts: map[string]string{}, answer: answer}
	stop = h.open(t)
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
		"profiles":{"dev":{"adapter":"fake","access":"read_only"}},
		"tools":[{"name":"send","kind":"code","language":"go","source":%q,"description":"Sends","outside":true,"timeout":"1s",
			"examples":[{"input":{"to":"a"},"output":{"id":{"is":"any"}}}]}],
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"write","type":"agent","profile":"dev"},
			{"id":"tell","type":"tool","tool":"send","with":{"to":{"from":"write"}},"on_failure":%q},
			{"id":"close","type":"agent","profile":"dev"}]}}}`, t.TempDir(), sendCode, onFailure)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return h, stop
}

func (h *toolHub) submit(t *testing.T) string {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func TestToolStepHandsOverWhatTheToolReturns(t *testing.T) {
	h, _ := newToolHub(t, "stop", func(context.Context) ([]byte, error) { return []byte(`{"id":"m1"}`), nil })
	id := h.submit(t)
	hubtest.WaitForStatus(t, h.db, id, tasks.Succeeded)
	if used := h.used(); len(used) != 1 || used[0] != `{"to":"Hello, Ana."}` {
		t.Errorf("the tool received %q", used)
	}
	if prompt := h.prompts["close"]; !strings.Contains(prompt, `"handoff":{"id":"m1"}`) {
		t.Errorf("the next agent does not know what the tool returned: %s", prompt)
	}
}

func TestToolStepFailure(t *testing.T) {
	refuse := func(context.Context) ([]byte, error) { return nil, errors.New("the number does not exist") }
	h, _ := newToolHub(t, "stop", refuse)
	task := hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Failed)
	if !strings.Contains(task.Reason, "the number does not exist") || h.prompts["close"] != "" {
		t.Errorf("reason = %q", task.Reason)
	}
	h, _ = newToolHub(t, "continue", refuse)
	hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Succeeded)
	if prompt := h.prompts["close"]; !strings.Contains(prompt, `the number does not exist`) || !strings.Contains(prompt, `"ok":false`) {
		t.Errorf("the next agent does not know that the tool failed: %s", prompt)
	}
}

// What may have acted already is never repeated without a person.
func TestToolStepInDoubtAsks(t *testing.T) {
	wait := func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	h, _ := newToolHub(t, "continue", wait)
	hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Interrupted)

	h, _ = newToolHub(t, "continue", func(context.Context) ([]byte, error) { return nil, fmt.Errorf("%w: EOF", tools.ErrUncertain) })
	task := hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Interrupted)
	if !strings.Contains(task.Reason, "EOF") || len(h.used()) != 1 {
		t.Errorf("reason = %q after %d uses", task.Reason, len(h.used()))
	}

	h, _ = newToolHub(t, "stop", func(context.Context) ([]byte, error) { return []byte(`{"id":"m1"}`), nil })
	id := h.submit(t)
	hubtest.WaitForStatus(t, h.db, id, tasks.Succeeded)
	if events, err := h.db.Events(t.Context(), id, tasks.ToolStarted); err != nil || len(events) != 1 {
		t.Errorf("starts = %d, %v", len(events), err)
	}
}

func TestToolStepCutByTheDaemonIsNotRepeated(t *testing.T) {
	started := make(chan struct{}, 1)
	h, stop := newToolHub(t, "stop", func(ctx context.Context) ([]byte, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	id := h.submit(t)
	<-started
	stop()
	h.open(t)
	hubtest.WaitForStatus(t, h.db, id, tasks.Interrupted)
	if used := h.used(); len(used) != 1 {
		t.Errorf("the tool ran %d times", len(used))
	}
}

// A webhook that refuses the message fails the step with what it answered.
func TestToolStepTellsThatAWebhookRefused(t *testing.T) {
	h := &toolHub{dir: t.TempDir(), kind: "webhook", prompts: map[string]string{}, answer: func(context.Context) ([]byte, error) {
		return []byte(`{"sent":false,"status":404,"error":"example.com answered 404 Not Found"}`), nil
	}}
	h.open(t)
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
		"profiles":{"dev":{"adapter":"fake","access":"read_only"}},
		"tools":[{"name":"chat","kind":"webhook","credential":"secret:chat","description":"Tells the team","effect":false}],
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"write","type":"agent","profile":"dev"},
			{"id":"tell","type":"tool","tool":"chat","with":{"body":{"from":"write"}},"on_failure":"continue"},
			{"id":"close","type":"agent","profile":"dev"}]}}}`, t.TempDir())
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Succeeded)
	if used := h.used(); len(used) != 1 || used[0] != `{"body":"Hello, Ana."}` {
		t.Errorf("the webhook got %q", used)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := h.prompts["close"]; !strings.Contains(got, "answered 404 Not Found") {
		t.Errorf("the next agent reads %q", got)
	}
}
