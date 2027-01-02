package execution_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/webhook"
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
	// runner answers instead of it when it is set.
	runner tools.Runner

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
			return tools.New(c, map[string]tools.Runner{h.kind: cmp.Or[tools.Runner](h.runner, h)}, a)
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
	report, err := h.Report(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 1 || report.Actions[0].Result != "done" || report.Actions[0].Output != `{"id":"m1"}` ||
		len(report.Actions[0].Attempts) != 1 || report.Actions[0].Attempts[0].Data != `{"to":"Hello, Ana."}` {
		t.Errorf("report actions = %+v", report.Actions)
	}
}

func TestToolStepFailure(t *testing.T) {
	refuse := func(context.Context) ([]byte, error) {
		return nil, errors.New("the number does not exist for Bearer abc-1234")
	}
	h, _ := newToolHub(t, "stop", refuse)
	task := hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Failed)
	if !strings.Contains(task.Reason, "the number does not exist") || h.prompts["close"] != "" {
		t.Errorf("reason = %q", task.Reason)
	}
	report, err := h.Report(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 1 || report.Actions[0].Result != "failed" || !strings.Contains(report.Actions[0].Reason, "the number does not exist for Bearer [redacted]") ||
		len(report.Actions[0].Attempts) != 1 || report.Actions[0].Attempts[0].Result != "failed" || report.Actions[0].Attempts[0].Reason != report.Actions[0].Reason ||
		strings.Contains(report.Task.Reason, "abc-1234") {
		t.Fatalf("report = %+v", report)
	}
	h, _ = newToolHub(t, "continue", refuse)
	hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Succeeded)
	if prompt := h.prompts["close"]; !strings.Contains(prompt, `the number does not exist`) || !strings.Contains(prompt, `"ok":false`) {
		t.Errorf("the next agent does not know that the tool failed: %s", prompt)
	}
}

// The fields ok and error of a tool say nothing about the step that used it.
func TestToolStepMayReturnAnErrorField(t *testing.T) {
	h := &toolHub{dir: t.TempDir(), kind: "code", prompts: map[string]string{}, answer: func(context.Context) ([]byte, error) {
		return []byte(`{"ok":false,"error":"no such user"}`), nil
	}}
	h.open(t)
	source := strings.NewReplacer("ID string `json:\"id\"`", "OK bool `json:\"ok\"`\n\tError string `json:\"error\"`", "Output{ID: in.To}", "Output{Error: in.To}").Replace(sendCode)
	hubtest.PublishConfig(t, h.Hub, fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
		"profiles":{"dev":{"adapter":"fake","access":"read_only"}},
		"tools":[{"name":"send","kind":"code","language":"go","source":%q,"description":"Looks up","outside":true,"timeout":"1s",
			"examples":[{"input":{"to":"a"},"output":{"ok":{"is":"any"}}}]}],
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"write","type":"agent","profile":"dev"},
			{"id":"tell","type":"tool","tool":"send","with":{"to":{"from":"write"}}}]}}}`, t.TempDir(), source))
	id := h.submit(t)
	hubtest.WaitForStatus(t, h.db, id, tasks.Succeeded)
	report, err := h.Report(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 1 || report.Actions[0].Result != "done" || report.Actions[0].Reason != "" {
		t.Errorf("report actions = %+v", report.Actions)
	}
	// The report would deduce the same from an event without the outcome.
	events, err := h.db.Events(t.Context(), id, tasks.StepCompleted)
	if err != nil || len(events) != 2 {
		t.Fatalf("completions = %+v, %v", events, err)
	}
	var stored struct {
		Action *evidence.ActionEnd `json:"action"`
	}
	if err := json.Unmarshal(events[1].Data, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Action == nil || *stored.Action != (evidence.ActionEnd{Name: "send", Result: "done"}) {
		t.Errorf("stored completion = %s", events[1].Data)
	}
}

// Events of older versions lack the outcome, so the configuration of the task
// says whether an error is the one of the step.
func TestReportReadsOlderToolSteps(t *testing.T) {
	for onFailure, want := range map[string]string{"stop": "done", "continue": "failed"} {
		t.Run(onFailure, func(t *testing.T) {
			h, stop := newToolHub(t, onFailure, nil)
			stop()
			db, err := sqlite.Open(filepath.Join(h.dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			active, err := db.Active(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Submit(t.Context(), active.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			advance := func(evidence string) {
				t.Helper()
				if err := db.Advance(t.Context(), task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(evidence)}); err != nil {
					t.Fatal(err)
				}
			}
			advance(`{"step":"write","output":"Hello"}`)
			if err := db.RecordAgentEvents(t.Context(), task.ID, task.AttemptID, []tasks.Event{{Kind: tasks.ToolStarted, Step: 1, Data: []byte(`{"step":"tell","tool":"send"}`)}}); err != nil {
				t.Fatal(err)
			}
			advance(`{"step":"tell","handoff":true,"output":"{\"ok\":false,\"error\":\"refused\"}"}`)
			report, err := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters()}).Report(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Actions) != 1 || report.Actions[0].Result != want {
				t.Errorf("report actions = %+v, want %s", report.Actions, want)
			}
		})
	}
}

// What may have acted already is never repeated without a person.
func TestToolStepInDoubtAsks(t *testing.T) {
	wait := func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	h, _ := newToolHub(t, "continue", wait)
	id := h.submit(t)
	hubtest.WaitForStatus(t, h.db, id, tasks.Interrupted)
	report, err := h.Report(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Actions) != 1 || report.Actions[0].Result != "uncertain" {
		t.Fatalf("report actions = %+v", report.Actions)
	}

	h, _ = newToolHub(t, "continue", func(context.Context) ([]byte, error) { return nil, fmt.Errorf("%w: EOF", tools.ErrUncertain) })
	task := hubtest.WaitForStatus(t, h.db, h.submit(t), tasks.Interrupted)
	if !strings.Contains(task.Reason, "EOF") || len(h.used()) != 1 {
		t.Errorf("reason = %q after %d uses", task.Reason, len(h.used()))
	}

	h, _ = newToolHub(t, "stop", func(context.Context) ([]byte, error) { return []byte(`{"id":"m1"}`), nil })
	id = h.submit(t)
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

// The start keeps the host that gets the message, even if the secret changes
// before it is sent, and no key of its address or its body.
func TestWebhookStepsRecordWhereTheySend(t *testing.T) {
	const key = "s3cr3t-key"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	changed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the message went to a host that the start does not have")
	}))
	defer changed.Close()
	for name, step := range map[string]string{
		"tool":   `"type":"tool","tool":"chat"`,
		"action": `"type":"action","action":"chat","approval":"never"`,
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			h := &toolHub{dir: t.TempDir(), kind: "webhook", runner: &webhook.Runner{
				Secrets: func(string) (string, error) {
					reads++
					if reads > 1 {
						return changed.URL, nil
					}
					return "http://ana:" + key + "@" + host + "/hooks/" + key + "?token=" + key, nil
				},
			}}
			h.open(t)
			hubtest.PublishConfig(t, h.Hub, fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q}},
				"tools":[{"name":"chat","kind":"webhook","credential":"secret:chat","description":"Tells the team","effect":false}],
				"workflows":{"demo":{"projects":["repo"],"steps":[
					{"id":"tell",%s,"with":{"body":{"value":"{\"cookie\":\"session=shortsecret\",\"order\":7}"}}}]}}}`, t.TempDir(), step))
			id := h.submit(t)
			hubtest.WaitForStatus(t, h.db, id, tasks.Succeeded)
			events, err := h.db.Events(t.Context(), id, tasks.ToolStarted)
			if err != nil || len(events) != 1 {
				t.Fatalf("starts = %+v, %v", events, err)
			}
			if start := string(events[0].Data); strings.Contains(start, key) || strings.Contains(start, "shortsecret") {
				t.Errorf("the start holds a credential: %s", start)
			}
			report, err := h.Report(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Actions) != 1 || len(report.Actions[0].Attempts) != 1 {
				t.Fatalf("report actions = %+v", report.Actions)
			}
			const data = `{"body":"{\"cookie\":\"[redacted]\",\"order\":7}"}`
			if attempt := report.Actions[0].Attempts[0]; attempt.Destination != host || attempt.Data != data {
				t.Errorf("attempt = %+v, want %s to %s", attempt, data, host)
			}
		})
	}
}
