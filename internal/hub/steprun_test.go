package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// continueConfig is a one-step workflow whose profile may continue maxContinues times.
func continueConfig(maxContinues int, extra string) string {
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

// invocationScript decides how invocation n (counted per task) of a task answers.
type invocationScript func(taskID string, n int, step agents.Step) (fake.Config, error)

// continueAgent records every invocation and answers it through the fake adapter,
// so logs, events and usage follow the production path.
type continueAgent struct {
	mu     sync.Mutex
	script invocationScript
	counts map[string]int
	calls  []agents.Step
}

func (a *continueAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	taskID := filepath.Base(step.Workspace)
	a.mu.Lock()
	n := a.counts[taskID]
	a.counts[taskID]++
	a.calls = append(a.calls, step)
	a.mu.Unlock()
	cfg, err := a.script(taskID, n, step)
	if err != nil {
		return agents.Result{ExitCode: -1}, err
	}
	return fake.New(cfg).Run(ctx, step, sink)
}

func (a *continueAgent) steps() []agents.Step {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]agents.Step(nil), a.calls...)
}

// reply is one scripted invocation. Tokens identify the invocation in the usage ledger.
func reply(message, session string, tokens int64) fake.Config {
	return fake.Config{Message: message, SessionID: session, Usage: &agents.Usage{Known: true, TokensIn: tokens, TokensOut: 1}}
}

type continueHub struct {
	*Hub
	db    *sqlite.Store
	agent *continueAgent
	clock *testClock
}

func startContinueHub(t *testing.T, config string, script invocationScript) *continueHub {
	t.Helper()
	return startContinueHubOn(t, config, script, "original", func(db storage.Store) storage.Store { return db })
}

// startContinueHubEmptyDiff is startContinueHub with an empty workspace diff.
func startContinueHubEmptyDiff(t *testing.T, config string, script invocationScript) *continueHub {
	t.Helper()
	return startContinueHubOn(t, config, script, "", func(db storage.Store) storage.Store { return db })
}

// startContinueHubOn lets a test choose the workspace diff and wrap the store the hub writes through.
func startContinueHubOn(t *testing.T, config string, script invocationScript, diff string, wrap func(storage.Store) storage.Store) *continueHub {
	t.Helper()
	db := openTestStore(t)
	agent := &continueAgent{script: script, counts: map[string]int{}}
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	ws := &acceptanceWorkspace{diff: []byte(diff)}
	h := New(Deps{
		Store: wrap(db), Workspace: ws, StateDir: t.TempDir(), Now: clock.Now,
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checkAdapter {
				return fake.New(fake.Config{Message: "check ok"}), nil
			}
			return agent, nil
		},
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return &continueHub{Hub: h, db: db, agent: agent, clock: clock}
}

func (c *continueHub) submit(t *testing.T, project string) tasks.Task {
	t.Helper()
	task, _, err := c.Submit(t.Context(), storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (c *continueHub) continued(t *testing.T, id string) []tasks.Event {
	t.Helper()
	events, err := c.db.Events(t.Context(), id, tasks.StepContinued)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (c *continueHub) tokens(t *testing.T, id string) (total int64) {
	t.Helper()
	rows, err := c.db.UsageSince(t.Context(), time.Time{})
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

func (c *continueHub) eventCount(t *testing.T, id string, kind tasks.EventKind) int {
	t.Helper()
	events, err := c.db.Events(t.Context(), id, kind)
	if err != nil {
		t.Fatal(err)
	}
	return len(events)
}

func sequence(configs ...fake.Config) invocationScript {
	return func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n >= len(configs) {
			return fake.Config{}, fmt.Errorf("unexpected invocation %d", n)
		}
		return configs[n], nil
	}
}

func TestIncompleteReportContinuesTheSameSessionUntilDone(t *testing.T) {
	c := startContinueHub(t, continueConfig(2, ""), sequence(
		reply(incompleteReport, "sess-a", 1), reply(incompleteReport, "sess-a", 10), reply(doneReport, "sess-a", 100)))
	task := c.submit(t, "repo")
	approval := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 {
		t.Fatalf("invocations = %d, want 3", len(calls))
	}
	if !strings.Contains(calls[0].Prompt, `"status":"done"`) || calls[0].Session != "" || !calls[0].PersistSession {
		t.Fatalf("first invocation = %+v", calls[0])
	}
	for i, call := range calls[1:] {
		if call.Prompt != continuationPrompt || call.Session != "sess-a" || !call.PersistSession || call.Workspace != calls[0].Workspace {
			t.Fatalf("continuation %d = %+v", i+1, call)
		}
	}
	for i, name := range []string{"implement.log", "implement.2.log", "implement.3.log"} {
		if filepath.Base(calls[i].LogPath) != name {
			t.Errorf("log %d = %s, want %s", i, calls[i].LogPath, name)
		}
		if _, err := os.Stat(calls[i].LogPath); err != nil {
			t.Error(err)
		}
	}
	if approval.SessionID != "" {
		t.Errorf("continuation session leaked into the task: %q", approval.SessionID)
	}
	if got := c.eventCount(t, task.ID, tasks.StepCompleted); got != 1 {
		t.Errorf("step_completed events = %d, want 1", got)
	}
	events := c.continued(t, task.ID)
	if len(events) != 2 {
		t.Fatalf("step_continued events = %+v", events)
	}
	want := `{"step":"implement","profile":"dev","provider":"fake","ordinal":2,"fix_attempt":0,"previous_log":"artifacts/` + task.ID + `/implement.2.log"}`
	if string(events[1].Data) != want || strings.Contains(string(events[0].Data), "sess-a") {
		t.Errorf("second event = %s, want %s", events[1].Data, want)
	}
	if got := c.tokens(t, task.ID); got != 111 {
		t.Errorf("tokens in = %d, want 111 (one usage row per invocation)", got)
	}
	if got := soleApprovalSubject(t, c.db); !strings.Contains(got, `"handoff":true`) {
		t.Errorf("approval evidence = %s", got)
	}
}

func soleApprovalSubject(t *testing.T, db storage.Reader) string {
	t.Helper()
	return string(soleApproval(t, db).Subject)
}

func TestContinuationBudgetExhaustionFailsWithUsage(t *testing.T) {
	c := startContinueHub(t, continueConfig(1, ""), sequence(reply(incompleteReport, "s", 1), reply(incompleteReport, "s", 10)))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got := len(c.agent.steps()); got != 2 {
		t.Errorf("invocations = %d, want 2", got)
	}
	if got := len(c.continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
	if got := c.tokens(t, task.ID); got != 11 {
		t.Errorf("tokens in = %d, want 11 (the final invocation reaches Finish)", got)
	}
	if approvals, err := c.db.Approvals(t.Context()); err != nil || len(approvals) != 0 || c.eventCount(t, task.ID, tasks.StepCompleted) != 0 {
		t.Errorf("approvals = %+v, %v", approvals, err)
	}
}

func TestInvalidReportsNeverContinue(t *testing.T) {
	for name, report := range map[string]string{
		"incomplete with undeclared field": "```json\n{\"status\":\"incomplete\",\"note\":\"x\"}\n```",
		"no json":                          "all done, trust me",
		"done without required field":      "```json\n{\"status\":\"done\"}\n```",
		"unknown status":                   "```json\n{\"status\":\"later\",\"summary\":\"x\"}\n```",
	} {
		t.Run(name, func(t *testing.T) {
			c := startContinueHub(t, continueConfig(2, ""), sequence(reply(report, "s", 1)))
			task := c.submit(t, "repo")
			failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
			if !strings.HasPrefix(failed.Reason, "handoff invalid") {
				t.Fatalf("reason = %q", failed.Reason)
			}
			if len(c.agent.steps()) != 1 || len(c.continued(t, task.ID)) != 0 || c.tokens(t, task.ID) != 1 {
				t.Fatalf("invocations = %d, continued = %d, tokens = %d", len(c.agent.steps()), len(c.continued(t, task.ID)), c.tokens(t, task.ID))
			}
		})
	}
}

func TestContinuationNeedsTheReportedSession(t *testing.T) {
	for name, tt := range map[string]struct {
		script invocationScript
		calls  int
	}{
		"missing":  {sequence(reply(incompleteReport, "", 1)), 1},
		"replaced": {sequence(reply(incompleteReport, "sess-a", 1), reply(incompleteReport, "sess-b", 10)), 2},
	} {
		t.Run(name, func(t *testing.T) {
			c := startContinueHub(t, continueConfig(3, ""), tt.script)
			task := c.submit(t, "repo")
			failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
			if !strings.HasPrefix(failed.Reason, "continuation_session_unavailable:") || len(c.agent.steps()) != tt.calls {
				t.Fatalf("reason = %q after %d invocations", failed.Reason, len(c.agent.steps()))
			}
			if got := len(c.continued(t, task.ID)); got != tt.calls-1 {
				t.Errorf("step_continued events = %d", got)
			}
		})
	}
}

func TestResumeWithoutReportedSessionKeepsTheExplicitID(t *testing.T) {
	c := startContinueHub(t, continueConfig(2, ""), sequence(
		reply(incompleteReport, "sess-a", 1), reply(incompleteReport, "", 10), reply(doneReport, "", 100)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[1].Session != "sess-a" || calls[2].Session != "sess-a" {
		t.Fatalf("sessions = %+v", calls)
	}
}

func TestOrdinaryFailuresDoNotContinue(t *testing.T) {
	for name, tt := range map[string]struct {
		config string
		script invocationScript
		reason string
	}{
		"nonzero exit": {continueConfig(2, ""), func(string, int, agents.Step) (fake.Config, error) {
			cfg := reply(incompleteReport, "s", 1)
			cfg.ExitCode, cfg.Failure = 3, "API Error: overloaded"
			return cfg, nil
		}, "step implement failed with exit status 3; see artifacts/t_0001/implement.log\nAPI Error: overloaded"},
		"turn limit": {continueConfig(2, `,"max_turns":2`), func(string, int, agents.Step) (fake.Config, error) {
			return fake.Config{}, errors.New("claude: maximum number of turns reached")
		}, "maximum number of turns"},
		"output cap": {continueConfig(2, `,"max_output_bytes":1024`), func(string, int, agents.Step) (fake.Config, error) {
			cfg := reply(incompleteReport, "s", 1)
			cfg.Events = []agents.Event{{Kind: agents.EventMessage, Text: strings.Repeat("x", 2048)}}
			return cfg, nil
		}, "output limit reached"},
	} {
		t.Run(name, func(t *testing.T) {
			c := startContinueHub(t, tt.config, tt.script)
			task := c.submit(t, "repo")
			failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
			if !strings.Contains(failed.Reason, tt.reason) || len(c.agent.steps()) != 1 || len(c.continued(t, task.ID)) != 0 {
				t.Fatalf("reason = %q, invocations = %d", failed.Reason, len(c.agent.steps()))
			}
		})
	}
}

func TestCancellationDuringContinuationStopsTheTask(t *testing.T) {
	entered := make(chan struct{})
	c := startContinueHub(t, continueConfig(2, ""), func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 0 {
			return reply(incompleteReport, "s", 1), nil
		}
		close(entered)
		cfg := reply(incompleteReport, "s", 10)
		cfg.Hang = true
		return cfg, nil
	})
	task := c.submit(t, "repo")
	select {
	case <-entered:
	case <-time.After(testWait):
		t.Fatal("continuation never started")
	}
	if err := c.Cancel(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, c.db, task.ID, tasks.Cancelled)
	if got := len(c.agent.steps()); got != 2 || c.eventCount(t, task.ID, tasks.StepCompleted) != 0 {
		t.Fatalf("invocations = %d", got)
	}
}

func TestCancelRequestedBetweenInvocationsBlocksTheContinuation(t *testing.T) {
	var c *continueHub
	c = startContinueHub(t, continueConfig(2, ""), func(id string, _ int, _ agents.Step) (fake.Config, error) {
		if err := c.db.Cancel(context.Background(), id); err != nil {
			return fake.Config{}, err
		}
		return reply(incompleteReport, "s", 1), nil
	})
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.Cancelled)
	if len(c.agent.steps()) != 1 || len(c.continued(t, task.ID)) != 0 || c.tokens(t, task.ID) != 1 {
		t.Fatalf("invocations = %d, continued = %d", len(c.agent.steps()), len(c.continued(t, task.ID)))
	}
}

func TestPolicyChangeBetweenInvocationsHoldsTheContinuation(t *testing.T) {
	var c *continueHub
	c = startContinueHub(t, continueConfig(2, ""), func(string, int, agents.Step) (fake.Config, error) {
		active, err := c.db.Active(context.Background())
		if err != nil {
			return fake.Config{}, err
		}
		changed := strings.Replace(continueConfig(2, ""), `"root":"/repo"`, `"root":"/moved"`, 1)
		if _, err := c.Publish(context.Background(), []byte(changed), active.ID, true); err != nil {
			return fake.Config{}, err
		}
		return reply(incompleteReport, "s", 1), nil
	})
	task := c.submit(t, "repo")
	held := waitForStatus(t, c.db, task.ID, tasks.Paused)
	if held.Reason != tasks.PauseConfigChanged || len(c.agent.steps()) != 1 || len(c.continued(t, task.ID)) != 0 {
		t.Fatalf("reason = %q, invocations = %d", held.Reason, len(c.agent.steps()))
	}
}

func TestQuotaDuringContinuationRestartsFreshFromTheCursor(t *testing.T) {
	resumeAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	c := startContinueHub(t, continueConfig(1, ""), sequence(
		reply(incompleteReport, "sess-a", 1),
		func() fake.Config {
			cfg := reply(incompleteReport, "sess-a", 10)
			cfg.Quota = &agents.QuotaError{ResumeAt: resumeAt, Message: "weekly limit"}
			return cfg
		}(),
		reply(doneReport, "sess-b", 100)))
	task := c.submit(t, "repo")
	paused := waitForStatus(t, c.db, task.ID, tasks.Paused)
	if paused.SessionID != "" || len(c.continued(t, task.ID)) != 1 {
		t.Fatalf("paused = %+v, continued = %d", paused, len(c.continued(t, task.ID)))
	}
	c.clock.Advance(3 * time.Hour)
	c.notify.signal()
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[2].Prompt != modelFallbackPreamble+calls[0].Prompt || calls[2].Session != "" || !calls[2].PersistSession {
		t.Fatalf("restart = %+v", calls)
	}
	if got := len(c.continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
	if got := c.tokens(t, task.ID); got != 111 {
		t.Errorf("tokens in = %d, want 111", got)
	}
}

func TestBudgetSurvivesAQuotaPauseAcrossAttempts(t *testing.T) {
	resumeAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	quota := reply(incompleteReport, "s", 10)
	quota.Quota = &agents.QuotaError{ResumeAt: resumeAt, Message: "weekly limit"}
	// The first attempt spends the only continuation, then hits the limit.
	c := startContinueHub(t, continueConfig(1, ""), sequence(
		reply(incompleteReport, "a", 1), quota, reply(incompleteReport, "b", 100)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.Paused)
	c.clock.Advance(3 * time.Hour)
	c.notify.signal()
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") || len(c.continued(t, task.ID)) != 1 {
		t.Fatalf("reason = %q, continued = %d", failed.Reason, len(c.continued(t, task.ID)))
	}
}

const fixConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit","max_continues":2}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","max_fix_attempts":1,"output":{"fields":[
			{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
			{"name":"summary","type":"string","required":true,"max_bytes":40}]}},
		{"id":"verify","type":"check"},
		{"id":"review","type":"approval","of":["implement","verify"]}
	]}},
	"approvals":{"timeout":"1h"}
}`

func TestContinuationInsideAFixSharesTheStepBudget(t *testing.T) {
	db := openTestStore(t)
	var mu sync.Mutex
	checkCount := 0
	agent := &continueAgent{counts: map[string]int{}, script: sequence(
		reply(doneReport, "s-first", 1), reply(incompleteReport, "s-fix", 10), reply(doneReport, "s-fix", 100))}
	h := New(Deps{
		Store: db, Workspace: &acceptanceWorkspace{diff: []byte("original")}, StateDir: t.TempDir(),
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != checkAdapter {
				return agent, nil
			}
			mu.Lock()
			defer mu.Unlock()
			checkCount++
			cfg := fake.Config{Message: "check: broken", ExitCode: 1}
			if checkCount > 1 {
				cfg = fake.Config{Message: "check: fixed"}
			}
			return fake.New(cfg), nil
		},
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(fixConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.steps()
	if len(calls) != 3 || calls[1].Session != "" || !strings.Contains(calls[1].Prompt, "The project check failed") ||
		calls[2].Prompt != continuationPrompt || calls[2].Session != "s-fix" {
		t.Fatalf("invocations = %+v", calls)
	}
	if filepath.Base(filepath.Dir(calls[1].LogPath)) != ".fix-1" || filepath.Base(calls[1].LogPath) != "implement.log" ||
		filepath.Dir(calls[2].LogPath) != filepath.Dir(calls[1].LogPath) || filepath.Base(calls[2].LogPath) != "implement.2.log" {
		t.Errorf("fix logs = %s, %s", calls[1].LogPath, calls[2].LogPath)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.StepContinued)
	if err != nil || len(events) != 1 || events[0].Step != 0 ||
		!strings.Contains(string(events[0].Data), `"ordinal":1,"fix_attempt":1,"previous_log":"artifacts/`+task.ID+`/.fix-1/implement.log"`) {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

func TestReviewRevisionsShareTheStepBudget(t *testing.T) {
	c := startContinueHub(t, continueConfig(2, ""), sequence(
		reply(incompleteReport, "s1", 1), reply(doneReport, "s1", 10),
		reply(incompleteReport, "s2", 100), reply(incompleteReport, "s2", 1000), reply(doneReport, "s2", 10000)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	first := soleApproval(t, c.db)
	if _, err := c.RequestChanges(t.Context(), first.ID, first.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	// The revision starts a new conversation, then needs two continuations but only one is left.
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	calls := c.agent.steps()
	if !strings.HasPrefix(failed.Reason, "incomplete:") || len(calls) != 4 {
		t.Fatalf("reason = %q, invocations = %d", failed.Reason, len(calls))
	}
	if !strings.Contains(calls[2].Prompt, "Reviewer feedback") || calls[2].Session != "" || calls[3].Prompt != continuationPrompt || calls[3].Session != "s2" {
		t.Fatalf("revision invocations = %+v", calls[2:])
	}
	events := c.continued(t, task.ID)
	if len(events) != 2 || !strings.Contains(string(events[1].Data), `"ordinal":2`) {
		t.Fatalf("events = %+v", events)
	}
	if got := c.tokens(t, task.ID); got != 1111 {
		t.Errorf("tokens in = %d, want 1111", got)
	}
}

func TestConcurrentTasksKeepSeparateSessionsAndBudgets(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
		gate sync.WaitGroup
	)
	gate.Add(2)
	c := startContinueHub(t, continueConfig(2, ""), func(id string, n int, _ agents.Step) (fake.Config, error) {
		mu.Lock()
		if !slices.Contains(seen, id) {
			seen = append(seen, id)
			gate.Done()
		}
		mu.Unlock()
		gate.Wait() // both tasks hold an invocation at the same time
		mu.Lock()
		heavy := slices.Min(seen)
		mu.Unlock()
		// One task needs two continuations and the other one: a shared budget of two would fail.
		session := "sess-" + id
		if (id == heavy && n < 2) || (id != heavy && n < 1) {
			return reply(incompleteReport, session, 1), nil
		}
		return reply(doneReport, session, 1), nil
	})
	first, second := c.submit(t, "repo"), c.submit(t, "other")
	waitForStatus(t, c.db, first.ID, tasks.AwaitingApproval)
	waitForStatus(t, c.db, second.ID, tasks.AwaitingApproval)
	for _, call := range c.agent.steps() {
		id := filepath.Base(call.Workspace)
		if call.Session != "" && call.Session != "sess-"+id {
			t.Errorf("task %s received session %q", id, call.Session)
		}
	}
	if a, b := len(c.continued(t, first.ID)), len(c.continued(t, second.ID)); a != 2 || b != 1 {
		t.Errorf("continuations = %d and %d, want 2 and 1", a, b)
	}
}

type mcpCaptureAgent struct{ step agents.Step }

func (a *mcpCaptureAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	a.step = step
	return agents.Result{}, errors.New("stop after capture")
}

func TestExecuteStepDirectMCPGrants(t *testing.T) {
	t.Setenv("GOWORKER_TEST_MCP_SOURCE", "secret-value")
	for _, grant := range []string{"direct", "direct.*", "direct.read"} {
		t.Run(grant, func(t *testing.T) {
			capture := &mcpCaptureAgent{}
			h := New(Deps{Store: openTestStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
			cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Adapter: "fake", Tools: []string{grant, "broker"}}}, Tools: []workflows.Tool{
				{Name: "direct", Kind: "mcp", Mode: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: map[string]string{"TOKEN": "env:GOWORKER_TEST_MCP_SOURCE"}, Expose: []string{"read"}},
				{Name: "ungranted", Kind: "mcp", Mode: "direct", Command: "/bin/other"},
				{Name: "broker", Kind: "mcp", Mode: "brokered", Command: "/bin/broker"},
			}}
			stream := &stepOutput{attempt: &attemptOutput{hub: h}}
			_, err := runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, stream)
			if err == nil {
				t.Fatal("expected capture error")
			}
			want := []agents.MCPServer{{Name: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: []string{"TOKEN=secret-value"}}}
			if !reflect.DeepEqual(capture.step.MCPServers, want) {
				t.Fatalf("servers = %#v, want %#v", capture.step.MCPServers, want)
			}
		})
	}
}

func TestExecuteStepDirectMCPMissingEnvironment(t *testing.T) {
	const source = "GOWORKER_TEST_MCP_MISSING_SOURCE"
	t.Setenv(source, "temporary")
	if err := os.Unsetenv(source); err != nil {
		t.Fatal(err)
	}
	cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Tools: []string{"direct"}}}, Tools: []workflows.Tool{{Name: "direct", Kind: "mcp", Mode: "direct", Env: map[string]string{"TOKEN": "env:" + source}}}}
	h := New(Deps{})
	_, err := runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &stepOutput{attempt: &attemptOutput{}})
	if err == nil || !strings.Contains(err.Error(), source) || strings.Contains(err.Error(), "temporary") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecuteStepSkillsResolution(t *testing.T) {
	for _, withSkill := range []bool{false, true} {
		capture := &mcpCaptureAgent{}
		h := New(Deps{Store: openTestStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
		profile := workflows.Profile{Adapter: "fake"}
		if withSkill {
			profile.Skills = []skills.Skill{{Name: "review"}}
		}
		cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": profile}}
		_, _ = runAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &stepOutput{attempt: &attemptOutput{hub: h}})
		if !reflect.DeepEqual(capture.step.Skills, profile.Skills) {
			t.Fatalf("skills: %#v", capture.step.Skills)
		}
	}
}

const handoffConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{
		"dev":{"adapter":"fake","access":"edit"},
		"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":8,"enum":["ok","fail"]}]}},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","from":["implement"]}
	]}}
}`

// handoffAgent answers the implement step with report and records every prompt.
type handoffAgent struct {
	report  string
	prompts chan string
}

func (a handoffAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.prompts <- step.Prompt
	message := "review done"
	if strings.Contains(step.Prompt, "Implement.") {
		message = a.report
	}
	return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
}

func runHandoff(t *testing.T, report string) (storage.Store, tasks.Task, chan string) {
	t.Helper()
	db := openTestStore(t)
	agent := handoffAgent{report: report, prompts: make(chan string, 4)}
	h := New(Deps{
		Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("diff")}}, StateDir: t.TempDir(), Specs: testAdapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != agents.Fake {
				return nil, fmt.Errorf("unexpected adapter %q", name)
			}
			return agent, nil
		},
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(handoffConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return db, task, agent.prompts
}

func TestReviewStepReceivesTypedHandoff(t *testing.T) {
	db, task, prompts := runHandoff(t, "Done.\n```json\n{\"verdict\": \"ok\"}\n```")
	waitForStatus(t, db, task.ID, tasks.Succeeded)
	implement, review := <-prompts, <-prompts
	if !strings.Contains(implement, "End your final reply with a ```json block") {
		t.Errorf("implement prompt lacks the handoff instruction: %s", implement)
	}
	if !strings.Contains(review, `"handoff":{"verdict":"ok"}`) || strings.Contains(review, "Done.") {
		t.Errorf("review prompt = %s", review)
	}
}

func TestBadHandoffFailsTheTask(t *testing.T) {
	for _, tt := range []struct{ name, report, reason string }{
		{"invalid", "```json\n{\"verdict\":\"maybe\"}\n```", "handoff invalid: handoff.verdict: must be one of"},
		{"oversize", "```json\n{\"verdict\":\"ok\",\"pad\":\"" + strings.Repeat("x", 17000) + "\"}\n```", "handoff exceeds 16384 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, task, prompts := runHandoff(t, tt.report)
			failed := waitForStatus(t, db, task.ID, tasks.Failed)
			<-prompts // the implement step
			if failed.Step != 0 || !strings.HasPrefix(failed.Reason, tt.reason) {
				t.Fatalf("task = %+v, want reason %q", failed, tt.reason)
			}
			select {
			case p := <-prompts:
				t.Fatalf("review step ran after a failed handoff: %s", p)
			default:
			}
		})
	}
}
