package hub

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const twoModelRun = `"adapter":"fake","models":["a","b"],"access":"edit"`

func TestFakeModelFallbackReachesApproval(t *testing.T) {
	const quotaModel = "quota-1h"
	cfg := strings.Replace(runConfig, `"adapter":"fake"`, `"adapter":"fake","models":["quota-1h","ok"]`, 1)
	agent := &continueAgent{counts: map[string]int{}, script: sequence(fake.Config{}, fake.Config{SessionID: "ok-session"})}
	db := openTestStore(t)
	h := New(Deps{Store: db, StateDir: t.TempDir(), Workspace: stubWorkspace{},
		Specs: testAdapters(), NewAgent: func(name string, opts agents.Options) (agents.Agent, error) {
			if name == agents.Fake {
				return agent, nil
			}
			return fakeFactory(name, opts)
		}})
	startHub(t, h)
	publishConfig(t, h, cfg)
	task := submitDemo(t, h)
	paused := waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.steps()
	if len(calls) != 2 || calls[0].Model != quotaModel || calls[1].Model != "ok" ||
		calls[1].Workspace != calls[0].Workspace || calls[1].Session != "" ||
		calls[1].Prompt != modelFallbackPreamble+calls[0].Prompt || calls[1].LogPath == calls[0].LogPath {
		t.Fatalf("calls = %+v", calls)
	}
	if paused.SessionID != "agent/ok:ok-session" {
		t.Fatalf("saved session = %q", paused.SessionID)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.ModelSelected || events[1].Kind != tasks.ModelFallback {
		t.Fatalf("model events = %+v, %v", events, err)
	}
	var selected modelSelection
	var fallback modelFallback
	if err := json.Unmarshal(events[0].Data, &selected); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(events[1].Data, &fallback); err != nil {
		t.Fatal(err)
	}
	if selected.Member != "agent" || selected.Profile != "agent" || selected.Model != quotaModel ||
		selected.Strategy != "fallback" || len(selected.Skipped) != 0 || fallback.From != quotaModel ||
		fallback.To != "ok" || fallback.Scope != agents.QuotaModel || fallback.ResumeAt.IsZero() {
		t.Fatalf("selection = %+v, fallback = %+v", selected, fallback)
	}
	rows, err := db.TaskSteps(t.Context(), task.ID)
	if err != nil || len(rows) != 2 || rows[0].Model != quotaModel || rows[0].TokensIn != nil || rows[1].Model != "ok" {
		t.Fatalf("usage = %+v, %v", rows, err)
	}
	providers, err := h.Providers(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f := providers.Providers[3]
	if f.Quota.State != "available" || len(f.Models) != 2 || f.Models[0].Model != "ok" ||
		f.Models[0].State != "available" || f.Models[1].Model != quotaModel || f.Models[1].State != "exhausted" {
		t.Fatalf("fake provider = %+v", f)
	}
}

func TestAllModelsExhaustedResumeAtEarliestReset(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	firstReset := now.Add(time.Hour)
	c := startContinueHub(t, cfg, sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: firstReset}}},
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"b": {ResumeAt: now.Add(2 * time.Hour)}}},
		reply(doneReport, "a-new", 10),
	))
	task := c.submit(t, "repo")
	paused := waitForStatus(t, c.db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(firstReset) {
		t.Fatalf("paused task = %+v", paused)
	}
	events, err := c.db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"exhausted":["a","b"]`) {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
	providers, err := c.Providers(t.Context(), false)
	if err != nil || providers.Providers[3].Quota.RenewsAt == nil || !providers.Providers[3].Quota.RenewsAt.Equal(firstReset) {
		t.Fatalf("providers = %+v, %v", providers, err)
	}
	c.clock.Advance(time.Hour)
	c.notify.signal()
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[0].Model != "a" || calls[1].Model != "b" || calls[2].Model != "a" ||
		!strings.HasPrefix(calls[2].Prompt, modelFallbackPreamble) || calls[2].Session != "" {
		t.Fatalf("calls = %+v", calls)
	}
	if got := c.eventCount(t, task.ID, tasks.ModelFallback); got != 2 {
		t.Fatalf("fallback count = %d", got)
	}
}

func TestReversedResetOrderRestartsKeptModelWithPreamble(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	secondReset := now.Add(time.Hour)
	c := startContinueHub(t, cfg, sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: now.Add(2 * time.Hour)}}},
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"b": {ResumeAt: secondReset}}},
		reply(doneReport, "b-new", 10),
	))
	task := c.submit(t, "repo")
	paused := waitForStatus(t, c.db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(secondReset) {
		t.Fatalf("paused task = %+v", paused)
	}
	c.clock.Advance(time.Hour)
	c.notify.signal()
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[2].Model != "b" || calls[2].Session != "" ||
		!strings.HasPrefix(calls[2].Prompt, modelFallbackPreamble) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestModelExhaustionIsSharedAcrossTasks(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	c := startContinueHub(t, cfg, func(_ string, _ int, step agents.Step) (fake.Config, error) {
		if step.Model == "a" {
			return fake.Config{Quota: &agents.QuotaError{Scope: agents.QuotaModel, ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}}, nil
		}
		return reply(doneReport, "b-session", 10), nil
	})
	x := c.submit(t, "repo")
	waitForStatus(t, c.db, x.ID, tasks.AwaitingApproval)
	y := c.submit(t, "other")
	waitForStatus(t, c.db, y.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[0].Model != "a" || calls[1].Model != "b" || calls[2].Model != "b" {
		t.Fatalf("calls = %+v", calls)
	}
	events, err := c.db.Events(t.Context(), y.ID, tasks.ModelSelected)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"skipped":["a"]`) {
		t.Fatalf("task Y selection = %+v, %v", events, err)
	}
}

func TestDefaultModelPauseMarksProviderExhausted(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	cfg = strings.Replace(cfg, `"profiles":{"dev":`, `"profiles":{"plain":{"adapter":"fake","access":"edit"},"dev":`, 1)
	cfg = strings.Replace(cfg, `"workflows":{"demo":`, `"workflows":{"plain":{"projects":["repo"],"steps":[{"id":"only","type":"agent","profile":"plain","prompt":"Go."}]},"demo":`, 1)
	reset := time.Date(2026, 3, 1, 11, 0, 0, 0, time.UTC)
	c := startContinueHub(t, cfg, sequence(fake.Config{Quota: &agents.QuotaError{ResumeAt: reset}}))
	task, _, err := c.Submit(t.Context(), storage.Request{Workflow: "plain", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, c.db, task.ID, tasks.Paused)
	providers, err := c.Providers(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f := providers.Providers[3]
	if f.Quota.State != "exhausted" || f.Quota.RenewsAt == nil || !f.Quota.RenewsAt.Equal(reset) ||
		len(f.Models) != 2 || f.Models[0].State != "exhausted" || f.Models[1].State != "exhausted" {
		t.Fatalf("fake provider = %+v", f)
	}
}

func TestRotateUsesRecordedUsageAndContinuationKeepsModel(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"],"model_strategy":"rotate"`)
	cfg = strings.Replace(cfg, `"profiles":{"dev":`, `"profiles":{"balanced":{"adapter":"fake","models":["a","b"],"model_strategy":"rotate"},"dev":`, 1)
	marker := `{"id":"review","type":"approval","of":["implement"]}`
	cfg = strings.Replace(cfg, marker, `{"id":"second","type":"agent","profile":"balanced"},
		{"id":"third","type":"agent","profile":"balanced"},`+marker, 1)
	// A records 12 tokens over two invocations. B records 12 on the
	// next step, leaving a list-order tie for the third step.
	c := startContinueHub(t, cfg, sequence(reply(incompleteReport, "a-session", 4),
		reply(doneReport, "a-session", 6), reply("second", "", 11), reply("third", "", 5)))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 4 || calls[0].Model != "a" || calls[1].Model != "a" || calls[1].Session != "a-session" ||
		calls[2].Model != "b" || calls[3].Model != "a" {
		t.Fatalf("rotated calls = %+v", calls)
	}
	if got := c.eventCount(t, task.ID, tasks.ModelSelected); got != 3 {
		t.Fatalf("selection count = %d", got)
	}
}

func TestModelFallbackDuringContinuationStartsNewSession(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	c := startContinueHub(t, cfg, sequence(
		reply(incompleteReport, "a-session", 8),
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {}}},
		reply(doneReport, "b-session", 16),
	))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 3 || calls[1].Model != "a" || calls[1].Session != "a-session" ||
		calls[2].Model != "b" || calls[2].Session != "" || calls[2].Prompt != modelFallbackPreamble+calls[0].Prompt {
		t.Fatalf("calls = %+v", calls)
	}
	if events := c.continued(t, task.ID); len(events) != 1 {
		t.Fatalf("continuation events = %+v", events)
	}
	rows, err := c.db.TaskSteps(t.Context(), task.ID)
	var models []string
	for _, row := range rows {
		models = append(models, row.Model)
	}
	if err != nil || !slices.Equal(models, []string{"a", "a", "b"}) {
		t.Fatalf("usage models = %v, %v", models, err)
	}
}

func TestProviderScopedQuotaSkipsAllFallbackModels(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	c := startContinueHub(t, cfg, sequence(fake.Config{Quota: &agents.QuotaError{Scope: agents.QuotaProvider}}))
	task := c.submit(t, "repo")
	paused := waitForStatus(t, c.db, task.ID, tasks.Paused)
	if len(c.agent.steps()) != 1 || !paused.ResumeAt.Equal(c.clock.Now().Add(defaultQuotaPause)) {
		t.Fatalf("paused task = %+v, calls = %+v", paused, c.agent.steps())
	}
	if got := c.eventCount(t, task.ID, tasks.ModelFallback); got != 0 {
		t.Fatalf("fallback count = %d", got)
	}
}

func TestFallbackModelSurvivesRestartAndRevision(t *testing.T) {
	cfg := strings.Replace(runConfig, `"adapter":"fake"`, twoModelRun, 1)
	// The stub workspace reports no changes.
	cfg = strings.Replace(cfg, `"profile":"agent"}`, `"profile":"agent","allow_empty":true}`, 1)
	dir := t.TempDir()
	db := openTestStore(t)
	agent := &continueAgent{counts: map[string]int{}, script: sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {}}},
		reply("implemented", "b-session", 10),
		reply("revised", "b-session", 10),
	)}
	deps := Deps{Store: db, StateDir: dir, Workspace: stubWorkspace{}, Specs: testAdapters(),
		NewAgent: func(name string, opts agents.Options) (agents.Agent, error) {
			if name == agents.Fake {
				return agent, nil
			}
			return fakeFactory(name, opts)
		}}
	first := New(deps)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- first.Run(ctx) }()
	<-first.Ready()
	publishConfig(t, first, cfg)
	task := submitDemo(t, first)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	initial := soleApproval(t, db)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	restarted := New(deps)
	if _, err := restarted.RequestChanges(t.Context(), initial.ID, initial.Hash, "revise the result"); err != nil {
		t.Fatal(err)
	}
	startHub(t, restarted)
	nextApproval(t, db, initial.ID)
	calls := agent.steps()
	if len(calls) != 3 || calls[2].Model != "b" || calls[2].Session != "b-session" ||
		!strings.Contains(calls[2].Prompt, "revise the result") || strings.HasPrefix(calls[2].Prompt, modelFallbackPreamble) {
		t.Fatalf("restarted calls = %+v", calls)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil || len(events) != 2 {
		t.Fatalf("model events across restart = %+v, %v", events, err)
	}
}

func TestRotateKeepsTheModelDuringCheckRepair(t *testing.T) {
	cfg := strings.Replace(runConfig, `"adapter":"fake"`, twoModelRun+`,"model_strategy":"rotate"`, 1)
	cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
	_, db, task := startCheckFixManifest(t, &checkFixAgent{fix: "fixed"}, cfg)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	rows, err := db.TaskSteps(t.Context(), task.ID)
	if err != nil || len(rows) != 2 || rows[0].Model != "a" || rows[1].Model != "a" {
		t.Fatalf("repair usage = %+v, %v", rows, err)
	}
}

func TestModelFallbackDoesNotRetryAnOrdinaryFailure(t *testing.T) {
	cfg := continueConfig(1, `,"models":["a","b"]`)
	c := startContinueHub(t, cfg, sequence(fake.Config{ExitCode: 7}))
	task := c.submit(t, "repo")
	failed := waitForStatus(t, c.db, task.ID, tasks.Failed)
	calls := c.agent.steps()
	if len(calls) != 1 || calls[0].Model != "a" || !strings.Contains(failed.Reason, "exit status 7") {
		t.Fatalf("failed task = %+v, calls = %+v", failed, calls)
	}
	if got := c.eventCount(t, task.ID, tasks.ModelFallback); got != 0 {
		t.Fatalf("fallback count = %d", got)
	}
}

// sharedConfig has an implementer and a reviewer that can use two providers each.
func sharedConfig(strategy string) string {
	config := strings.Replace(teamConfig, `"impl-a":{"adapter":"fake","model":"ada","access":"edit"}`,
		`"impl-a":{"adapter":"fake","model":"one","access":"edit","alternates":[{"adapter":"fake-b","model":"two"}],"adapter_strategy":"`+strategy+`"}`, 1)
	config = strings.Replace(config, `"rev-a":{"adapter":"fake","model":"lin"}`,
		`"rev-a":{"adapter":"fake","model":"one","alternates":[{"adapter":"fake-b","model":"two"}]}`, 1)
	config = strings.Replace(config, `		"bob":{"profile":"impl-b","role":"implementer","description":"Implements."},
`, "", 1)
	return strings.Replace(config, `,
		"sam":{"profile":"rev-b","role":"reviewer","description":"Reviews.","max_parallel":2}`, "", 1)
}

// stepModels returns the models of the agent calls of a task, in order.
func stepModels(agentsFor *memberAgents, task string) []string {
	var models []string
	for _, call := range agentsFor.all() {
		if call.task == task {
			models = append(models, call.step.Model)
		}
	}
	return models
}

func TestAlternatesShareTheTasks(t *testing.T) {
	for _, tt := range []struct {
		strategy string
		want     []string // the implementer of each task; the reviewer is the other one
	}{{"rotate", []string{"one", "two", "one", "two"}}, {"fallback", []string{"one", "one"}}} {
		t.Run(tt.strategy, func(t *testing.T) {
			db, agentsFor := openTestStore(t), newMemberAgents(false)
			h := teamHub(t, db, t.TempDir(), agentsFor)
			startHub(t, h)
			if _, err := h.Publish(t.Context(), []byte(sharedConfig(tt.strategy)), "none", true); err != nil {
				t.Fatal(err)
			}
			for i, implementer := range tt.want {
				task := submitRoute(t, h)
				gate := waitForApprovals(t, db, i+1)
				reviewer := map[string]string{"one": "two", "two": "one"}[implementer]
				if got := stepModels(agentsFor, task.ID); !slices.Equal(got, []string{implementer, reviewer}) {
					t.Fatalf("task %d ran on %v, want %s and %s", i, got, implementer, reviewer)
				}
				if i > 0 {
					continue
				}
				// The same task goes on with the same providers and does not take a turn.
				if _, err := h.RequestChanges(t.Context(), gate[0].ID, gate[0].Hash, "again"); err != nil {
					t.Fatal(err)
				}
				nextApproval(t, db, gate[0].ID)
				if got := stepModels(agentsFor, task.ID); !slices.Equal(got, []string{implementer, reviewer, implementer, reviewer}) {
					t.Fatalf("revision ran on %v", got)
				}
			}
			got := assignments(t, db, "t_0001")
			if len(got[0]) == 0 || got[0][0].Provider != "" {
				t.Fatalf("assignments = %+v, want no provider before the choice", got)
			}
		})
	}
}

func TestAlternateTakesOverWhenAProviderRunsOut(t *testing.T) {
	db := openTestStore(t)
	var mu sync.Mutex
	var calls []agents.Step
	out := true
	specs := append(testAdapters(), manifest.Adapter{Name: "fake-b"})
	h := New(Deps{Store: db, Workspace: &acceptanceWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: specs,
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checkAdapter {
				return fake.New(fake.Config{Message: "check passed"}), nil
			}
			return funcAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, step)
				if name == agents.Fake && out {
					return agents.Result{SessionID: "sess-fake"}, &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: time.Now().Add(time.Hour)}
				}
				return agents.Result{Output: "done", SessionID: "sess-" + name}, nil
			}), nil
		}})
	startHub(t, h)
	config := strings.Replace(sharedConfig("fallback"), `{"id":"review","type":"agent","role":"reviewer","cross_provider":true},`, "", 1)
	config = strings.Replace(config, `"of":["implement","review"],"revise":"implement"`, `"of":["implement"]`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task := submitRoute(t, h)
	gate := waitForApprovals(t, db, 1)[0]
	mu.Lock()
	if len(calls) != 2 || calls[0].Model != "one" || calls[1].Model != "two" || calls[1].Session != "" ||
		calls[1].Prompt != modelFallbackPreamble+calls[0].Prompt || calls[1].Workspace != calls[0].Workspace {
		t.Fatalf("calls = %+v", calls)
	}
	out = false
	mu.Unlock()
	events, err := db.Events(t.Context(), task.ID, tasks.ModelFallback)
	if err != nil || len(events) != 1 {
		t.Fatalf("fallback events = %+v, %v", events, err)
	}
	var change modelFallback
	if err := json.Unmarshal(events[0].Data, &change); err != nil {
		t.Fatal(err)
	}
	if change.FromProvider != "fake" || change.ToProvider != "fake-b" || change.Scope != agents.QuotaProvider || change.ResumeAt.IsZero() {
		t.Fatalf("fallback = %+v", change)
	}
	rows, err := db.TaskSteps(t.Context(), task.ID)
	if err != nil || len(rows) != 2 || rows[0].Provider != "fake" || rows[1].Provider != "fake-b" {
		t.Fatalf("usage = %+v, %v", rows, err)
	}
	// A change request goes back to the provider that did the work, in its conversation.
	if _, err := h.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	nextApproval(t, db, gate.ID)
	// Another task starts on the provider that still has quota.
	submitRoute(t, h)
	waitForApprovals(t, db, 2)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 || calls[2].Model != "two" || calls[2].Session != "sess-fake-b" || calls[3].Model != "two" || calls[3].Session != "" {
		t.Fatalf("calls = %+v", calls[2:])
	}
}

func TestTaskWaitsWhenEveryAlternateRanOut(t *testing.T) {
	db, agentsFor := openTestStore(t), newMemberAgents(false)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(sharedConfig("rotate")), "none", true); err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(time.Hour)
	h.markModelQuota("fake", "", &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: first.Add(time.Hour)})
	h.markModelQuota("fake-b", "", &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: first})
	task := submitRoute(t, h)
	paused := waitForStatus(t, db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(first.UTC().Truncate(time.Millisecond)) || len(agentsFor.all()) != 0 {
		t.Fatalf("paused until %v with %d calls, want %v and none", paused.ResumeAt, len(agentsFor.all()), first)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"exhausted":["fake/one","fake-b/two"]`) {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
}
