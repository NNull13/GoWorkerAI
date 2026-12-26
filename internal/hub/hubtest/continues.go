package hubtest

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// ContinueConfig is a one-step workflow whose profile may continue maxContinues times.
func ContinueConfig(maxContinues int, extra string) string {
	return fmt.Sprintf(`{
	"apiVersion":"goworker/v1","max_slots":2,
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}},"other":{"root":"/other"}},
	"profiles":{"dev":{"adapter":"fake","access":"edit","max_continues":%d%s}},
	"workflows":{"demo":{"projects":["repo","other"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","output":{"fields":[
			{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
			{"name":"summary","type":"string","required":true,"max_bytes":40}]}},
		{"id":"review","type":"approval","of":["implement"]}
	]}},
	"approvals":{"timeout":"1h"}
}`, maxContinues, extra)
}

// InvocationScript decides how invocation n (counted per task) of a task answers.
type InvocationScript func(taskID string, n int, step agents.Step) (fake.Config, error)

// ContinueAgent records every invocation and answers it through the fake adapter,
// so logs, events and usage follow the production path.
type ContinueAgent struct {
	mu     sync.Mutex
	Script InvocationScript
	Counts map[string]int
	calls  []agents.Step
}

func (a *ContinueAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	taskID := filepath.Base(step.Workspace)
	a.mu.Lock()
	n := a.Counts[taskID]
	a.Counts[taskID]++
	a.calls = append(a.calls, step)
	a.mu.Unlock()
	cfg, err := a.Script(taskID, n, step)
	if err != nil {
		return agents.Result{ExitCode: -1}, err
	}
	return fake.New(cfg).Run(ctx, step, sink)
}

func (a *ContinueAgent) Steps() []agents.Step {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]agents.Step(nil), a.calls...)
}

// Reply is one scripted invocation. Tokens identify the invocation in the usage ledger.
func Reply(message, session string, tokens int64) fake.Config {
	return fake.Config{Message: message, SessionID: session, Usage: &agents.Usage{Known: true, TokensIn: tokens, TokensOut: 1}}
}

type ContinueHub struct {
	*hub.Hub
	Db    *sqlite.Store
	Agent *ContinueAgent
	Clock *Clock
}

func StartContinueHub(t *testing.T, config string, script InvocationScript) *ContinueHub {
	t.Helper()
	return StartContinueHubOn(t, config, script, "original", func(db storage.Store) storage.Store { return db })
}

// StartContinueHubOn lets a test choose the workspace diff and wrap the store the hub writes through.
func StartContinueHubOn(t *testing.T, config string, script InvocationScript, diff string, wrap func(storage.Store) storage.Store) *ContinueHub {
	t.Helper()
	db := OpenStore(t)
	agent := &ContinueAgent{Script: script, Counts: map[string]int{}}
	clock := &Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	ws := &AcceptanceWorkspace{Diff: []byte(diff)}
	h := hub.New(hub.Deps{
		Store: wrap(db), Workspace: ws, StateDir: t.TempDir(), Now: clock.Now,
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checks.Adapter {
				return fake.New(fake.Config{Message: "check ok"}), nil
			}
			return agent, nil
		},
	})
	StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return &ContinueHub{Hub: h, Db: db, Agent: agent, Clock: clock}
}

func (c *ContinueHub) SubmitTask(t *testing.T, project string) tasks.Task {
	t.Helper()
	task, _, err := c.Submit(t.Context(), storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (c *ContinueHub) Continued(t *testing.T, id string) []tasks.Event {
	t.Helper()
	events, err := c.Db.Events(t.Context(), id, tasks.StepContinued)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (c *ContinueHub) Tokens(t *testing.T, id string) (total int64) {
	t.Helper()
	rows, err := c.Db.UsageSince(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.TaskID == id && row.TokensIn != nil {
			total += *row.TokensIn
		}
	}
	return total
}

func (c *ContinueHub) EventCount(t *testing.T, id string, kind tasks.EventKind) int {
	t.Helper()
	events, err := c.Db.Events(t.Context(), id, kind)
	if err != nil {
		t.Fatal(err)
	}
	return len(events)
}

func Sequence(configs ...fake.Config) InvocationScript {
	return func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n >= len(configs) {
			return fake.Config{}, fmt.Errorf("unexpected invocation %d", n)
		}
		return configs[n], nil
	}
}

func (c *ContinueHub) WantReason(t *testing.T, id, reason string) {
	t.Helper()
	events, err := c.Db.Events(t.Context(), id, tasks.AgentError)
	if err != nil || len(events) != 1 {
		t.Fatalf("agent_error events = %d, %v, want 1", len(events), err)
	}
	var got struct {
		StepID string `json:"step_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(events[0].Data, &got); err != nil || got.Reason != reason || got.StepID != "implement" {
		t.Fatalf("payload = %s, %v; want reason %s on step implement", events[0].Data, err, reason)
	}
}
