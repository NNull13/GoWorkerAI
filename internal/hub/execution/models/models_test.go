package models_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestFakeModelFallbackReachesApproval(t *testing.T) {
	const quotaModel = "quota-1h"
	cfg := strings.Replace(hubtest.RunConfig, `"adapter":"fake"`, `"adapter":"fake","models":["quota-1h","ok"]`, 1)
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(fake.Config{}, fake.Config{SessionID: "ok-session"})}
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: hubtest.StubWorkspace{},
		Specs: hubtest.Adapters(), NewAgent: func(name string, opts agents.Options) (agents.Agent, error) {
			if name == agents.Fake {
				return agent, nil
			}
			return hubtest.FakeFactory(name, opts)
		}})
	hubtest.StartHub(t, h)
	hubtest.PublishConfig(t, h, cfg)
	task := hubtest.SubmitDemo(t, h)
	paused := hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.Steps()
	if len(calls) != 2 || calls[0].Model != quotaModel || calls[1].Model != "ok" ||
		calls[1].Workspace != calls[0].Workspace || calls[1].Session != "" ||
		calls[1].Prompt != prompts.ModelFallbackPreamble+calls[0].Prompt || calls[1].LogPath == calls[0].LogPath {
		t.Fatalf("calls = %+v", calls)
	}
	if paused.SessionID != "agent/ok:ok-session" {
		t.Fatalf("saved session = %q", paused.SessionID)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.ModelSelected || events[1].Kind != tasks.ModelFallback {
		t.Fatalf("model events = %+v, %v", events, err)
	}
	var selected models.Selection
	var fallback models.Fallback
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
	quotas, err := h.Providers(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f := quotas.Providers[3]
	if f.Quota.State != "available" || len(f.Models) != 2 || f.Models[0].Model != "ok" ||
		f.Models[0].State != "available" || f.Models[1].Model != quotaModel || f.Models[1].State != "exhausted" {
		t.Fatalf("fake provider = %+v", f)
	}
}

func TestAllModelsExhaustedResumeAtEarliestReset(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	firstReset := now.Add(time.Hour)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: firstReset}}},
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"b": {ResumeAt: now.Add(2 * time.Hour)}}},
		hubtest.Reply(hubtest.DoneReport, "a-new", 10),
	))
	task := c.SubmitTask(t, "repo")
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(firstReset) {
		t.Fatalf("paused task = %+v", paused)
	}
	events, err := c.Db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"exhausted":["a","b"]`) {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
	quotas, err := c.Providers(t.Context(), false)
	if err != nil || quotas.Providers[3].Quota.RenewsAt == nil || !quotas.Providers[3].Quota.RenewsAt.Equal(firstReset) {
		t.Fatalf("providers = %+v, %v", quotas, err)
	}
	c.Clock.Advance(time.Hour)
	c.Intake.Notify.Signal()
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[0].Model != "a" || calls[1].Model != "b" || calls[2].Model != "a" ||
		!strings.HasPrefix(calls[2].Prompt, prompts.ModelFallbackPreamble) || calls[2].Session != "" {
		t.Fatalf("calls = %+v", calls)
	}
	if got := c.EventCount(t, task.ID, tasks.ModelFallback); got != 2 {
		t.Fatalf("fallback count = %d", got)
	}
}

// A person need not wait for the limit: with another model published, the task
// goes on from its partial work and does not try the refused one again.
func TestRepinGoesOnBeforeTheLimitEnds(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(1, `,"model":"a"`), hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: now.Add(4 * time.Hour)}}},
		hubtest.Reply(hubtest.DoneReport, "b-new", 10),
	))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if _, err := c.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "another provider first") {
		t.Fatalf("repin to the same configuration = %v", err)
	}
	active, err := c.Db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Publish(t.Context(), []byte(hubtest.ContinueConfig(1, `,"models":["a","b"]`)), active.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Repin(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 2 || calls[1].Model != "b" || calls[1].Session != "" || calls[1].Workspace != calls[0].Workspace ||
		!strings.HasPrefix(calls[1].Prompt, prompts.ModelFallbackPreamble) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestReversedResetOrderRestartsKeptModelWithPreamble(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	secondReset := now.Add(time.Hour)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: now.Add(2 * time.Hour)}}},
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"b": {ResumeAt: secondReset}}},
		hubtest.Reply(hubtest.DoneReport, "b-new", 10),
	))
	task := c.SubmitTask(t, "repo")
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(secondReset) {
		t.Fatalf("paused task = %+v", paused)
	}
	c.Clock.Advance(time.Hour)
	c.Intake.Notify.Signal()
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[2].Model != "b" || calls[2].Session != "" ||
		!strings.HasPrefix(calls[2].Prompt, prompts.ModelFallbackPreamble) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestModelExhaustionIsSharedAcrossTasks(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	c := hubtest.StartContinueHub(t, cfg, func(_ string, _ int, step agents.Step) (fake.Config, error) {
		if step.Model == "a" {
			return fake.Config{Quota: &agents.QuotaError{Scope: agents.QuotaModel, ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}}, nil
		}
		return hubtest.Reply(hubtest.DoneReport, "b-session", 10), nil
	})
	x := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, x.ID, tasks.AwaitingApproval)
	y := c.SubmitTask(t, "other")
	hubtest.WaitForStatus(t, c.Db, y.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[0].Model != "a" || calls[1].Model != "b" || calls[2].Model != "b" {
		t.Fatalf("calls = %+v", calls)
	}
	events, err := c.Db.Events(t.Context(), y.ID, tasks.ModelSelected)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"skipped":["a"]`) {
		t.Fatalf("task Y selection = %+v, %v", events, err)
	}
}

func TestDefaultModelPauseMarksProviderExhausted(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	cfg = strings.Replace(cfg, `"profiles":{"dev":`, `"profiles":{"plain":{"adapter":"fake","access":"edit"},"dev":`, 1)
	cfg = strings.Replace(cfg, `"workflows":{"demo":`, `"workflows":{"plain":{"projects":["repo"],"steps":[{"id":"only","type":"agent","profile":"plain","prompt":"Go."}]},"demo":`, 1)
	reset := time.Date(2026, 3, 1, 11, 0, 0, 0, time.UTC)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(fake.Config{Quota: &agents.QuotaError{ResumeAt: reset}}))
	task, _, err := c.Submit(t.Context(), storage.Request{Workflow: "plain", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	quotas, err := c.Providers(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	f := quotas.Providers[3]
	if f.Quota.State != "exhausted" || f.Quota.RenewsAt == nil || !f.Quota.RenewsAt.Equal(reset) ||
		len(f.Models) != 2 || f.Models[0].State != "exhausted" || f.Models[1].State != "exhausted" {
		t.Fatalf("fake provider = %+v", f)
	}
}

func TestRotateUsesRecordedUsageAndContinuationKeepsModel(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"],"model_strategy":"rotate"`)
	cfg = strings.Replace(cfg, `"profiles":{"dev":`, `"profiles":{"balanced":{"adapter":"fake","models":["a","b"],"model_strategy":"rotate"},"dev":`, 1)
	marker := `{"id":"review","type":"approval","of":["implement"]}`
	cfg = strings.Replace(cfg, marker, `{"id":"second","type":"agent","profile":"balanced"},
		{"id":"third","type":"agent","profile":"balanced"},`+marker, 1)
	// A records 12 tokens over two invocations. B records 12 on the
	// next step, leaving a list-order tie for the third step.
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(hubtest.Reply(hubtest.IncompleteReport, "a-session", 4),
		hubtest.Reply(hubtest.DoneReport, "a-session", 6), hubtest.Reply("second", "", 11), hubtest.Reply("third", "", 5)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 4 || calls[0].Model != "a" || calls[1].Model != "a" || calls[1].Session != "a-session" ||
		calls[2].Model != "b" || calls[3].Model != "a" {
		t.Fatalf("rotated calls = %+v", calls)
	}
	if got := c.EventCount(t, task.ID, tasks.ModelSelected); got != 3 {
		t.Fatalf("selection count = %d", got)
	}
}

func TestModelFallbackDuringContinuationStartsNewSession(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "a-session", 8),
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {}}},
		hubtest.Reply(hubtest.DoneReport, "b-session", 16),
	))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[1].Model != "a" || calls[1].Session != "a-session" ||
		calls[2].Model != "b" || calls[2].Session != "" || calls[2].Prompt != prompts.ModelFallbackPreamble+calls[0].Prompt {
		t.Fatalf("calls = %+v", calls)
	}
	if events := c.Continued(t, task.ID); len(events) != 1 {
		t.Fatalf("continuation events = %+v", events)
	}
	rows, err := c.Db.TaskSteps(t.Context(), task.ID)
	var listed []string
	for _, row := range rows {
		listed = append(listed, row.Model)
	}
	if err != nil || !slices.Equal(listed, []string{"a", "a", "b"}) {
		t.Fatalf("usage models = %v, %v", listed, err)
	}
}

func TestProviderScopedQuotaSkipsAllFallbackModels(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(fake.Config{Quota: &agents.QuotaError{Scope: agents.QuotaProvider}}))
	task := c.SubmitTask(t, "repo")
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if len(c.Agent.Steps()) != 1 || !paused.ResumeAt.Equal(c.Clock.Now().Add(providers.DefaultQuotaPause)) {
		t.Fatalf("paused task = %+v, calls = %+v", paused, c.Agent.Steps())
	}
	if got := c.EventCount(t, task.ID, tasks.ModelFallback); got != 0 {
		t.Fatalf("fallback count = %d", got)
	}
}

func TestFallbackModelSurvivesRestartAndRevision(t *testing.T) {
	cfg := strings.Replace(hubtest.RunConfig, `"adapter":"fake"`, hubtest.TwoModelRun, 1)
	// The stub workspace reports no changes.
	cfg = strings.Replace(cfg, `"profile":"agent"}`, `"profile":"agent","allow_empty":true}`, 1)
	dir := t.TempDir()
	db := hubtest.OpenStore(t)
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {}}},
		hubtest.Reply("implemented", "b-session", 10),
		hubtest.Reply("revised", "b-session", 10),
	)}
	deps := hub.Deps{Store: db, StateDir: dir, Workspace: hubtest.StubWorkspace{}, Specs: hubtest.Adapters(),
		NewAgent: func(name string, opts agents.Options) (agents.Agent, error) {
			if name == agents.Fake {
				return agent, nil
			}
			return hubtest.FakeFactory(name, opts)
		}}
	first := hub.New(deps)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- first.Run(ctx) }()
	<-first.Ready()
	hubtest.PublishConfig(t, first, cfg)
	task := hubtest.SubmitDemo(t, first)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	initial := hubtest.SoleApproval(t, db)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	restarted := hub.New(deps)
	if _, err := restarted.RequestChanges(t.Context(), initial.ID, initial.Hash, "revise the result"); err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, restarted)
	hubtest.NextApproval(t, db, initial.ID)
	calls := agent.Steps()
	if len(calls) != 3 || calls[2].Model != "b" || calls[2].Session != "b-session" ||
		!strings.Contains(calls[2].Prompt, "revise the result") || strings.HasPrefix(calls[2].Prompt, prompts.ModelFallbackPreamble) {
		t.Fatalf("restarted calls = %+v", calls)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ModelSelected, tasks.ModelFallback)
	if err != nil || len(events) != 2 {
		t.Fatalf("model events across restart = %+v, %v", events, err)
	}
}

func TestRotateKeepsTheModelDuringCheckRepair(t *testing.T) {
	cfg := strings.Replace(hubtest.RunConfig, `"adapter":"fake"`, hubtest.TwoModelRun+`,"model_strategy":"rotate"`, 1)
	cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
	_, db, task := hubtest.StartCheckFixManifest(t, &hubtest.CheckFixAgent{Fix: "fixed"}, cfg)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	rows, err := db.TaskSteps(t.Context(), task.ID)
	if err != nil || len(rows) != 2 || rows[0].Model != "a" || rows[1].Model != "a" {
		t.Fatalf("repair usage = %+v, %v", rows, err)
	}
}

func TestModelFallbackDoesNotRetryAnOrdinaryFailure(t *testing.T) {
	cfg := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	c := hubtest.StartContinueHub(t, cfg, hubtest.Sequence(fake.Config{ExitCode: 7}))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	calls := c.Agent.Steps()
	if len(calls) != 1 || calls[0].Model != "a" || !strings.Contains(failed.Reason, "exit status 7") {
		t.Fatalf("failed task = %+v, calls = %+v", failed, calls)
	}
	if got := c.EventCount(t, task.ID, tasks.ModelFallback); got != 0 {
		t.Fatalf("fallback count = %d", got)
	}
}

// sharedConfig has an implementer and a reviewer that can use two providers each.
func sharedConfig(strategy string) string {
	config := strings.Replace(hubtest.TeamConfig, `"impl-a":{"adapter":"fake","model":"ada","access":"edit"}`,
		`"impl-a":{"adapter":"fake","model":"one","access":"edit","alternates":[{"adapter":"fake-b","model":"two"}],"adapter_strategy":"`+strategy+`"}`, 1)
	config = strings.Replace(config, `"rev-a":{"adapter":"fake","model":"lin"}`,
		`"rev-a":{"adapter":"fake","model":"one","alternates":[{"adapter":"fake-b","model":"two"}]}`, 1)
	config = strings.Replace(config, `		"bob":{"profile":"impl-b","role":"implementer","description":"Implements."},
`, "", 1)
	return strings.Replace(config, `,
		"sam":{"profile":"rev-b","role":"reviewer","description":"Reviews.","max_parallel":2}`, "", 1)
}

// stepModels returns the models of the agent calls of a task, in order.
func stepModels(agentsFor *hubtest.MemberAgents, task string) []string {
	var listed []string
	for _, call := range agentsFor.All() {
		if call.Task == task {
			listed = append(listed, call.Step.Model)
		}
	}
	return listed
}

func TestAlternatesShareTheTasks(t *testing.T) {
	for _, tt := range []struct {
		strategy string
		want     []string // the implementer of each task; the reviewer is the other one
	}{{"rotate", []string{"one", "two", "one", "two"}}, {"fallback", []string{"one", "one"}}} {
		t.Run(tt.strategy, func(t *testing.T) {
			db, agentsFor := hubtest.OpenStore(t), hubtest.NewMemberAgents(false)
			h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
			hubtest.StartHub(t, h)
			if _, err := h.Publish(t.Context(), []byte(sharedConfig(tt.strategy)), "none", true); err != nil {
				t.Fatal(err)
			}
			for i, implementer := range tt.want {
				task := hubtest.SubmitRoute(t, h)
				gate := hubtest.WaitForApprovals(t, db, i+1)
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
				hubtest.NextApproval(t, db, gate[0].ID)
				if got := stepModels(agentsFor, task.ID); !slices.Equal(got, []string{implementer, reviewer, implementer, reviewer}) {
					t.Fatalf("revision ran on %v", got)
				}
			}
			got := hubtest.Assignments(t, db, "t_0001")
			if len(got[0]) == 0 || got[0][0].Provider != "" {
				t.Fatalf("assignments = %+v, want no provider before the choice", got)
			}
		})
	}
}

func TestAlternateTakesOverWhenAProviderRunsOut(t *testing.T) {
	db := hubtest.OpenStore(t)
	var mu sync.Mutex
	var calls []agents.Step
	out := true
	specs := append(hubtest.Adapters(), manifest.Adapter{Name: "fake-b"})
	h := hub.New(hub.Deps{Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: specs,
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checks.Adapter {
				return fake.New(fake.Config{Message: "check passed"}), nil
			}
			return hubtest.FuncAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, step)
				if name == agents.Fake && out {
					return agents.Result{SessionID: "sess-fake"}, &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: time.Now().Add(time.Hour)}
				}
				return agents.Result{Output: "done", SessionID: "sess-" + name}, nil
			}), nil
		}})
	hubtest.StartHub(t, h)
	config := strings.Replace(sharedConfig("fallback"), `{"id":"review","type":"agent","role":"reviewer","cross_provider":true},`, "", 1)
	config = strings.Replace(config, `"of":["implement","review"],"revise":"implement"`, `"of":["implement"]`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task := hubtest.SubmitRoute(t, h)
	gate := hubtest.WaitForApprovals(t, db, 1)[0]
	mu.Lock()
	if len(calls) != 2 || calls[0].Model != "one" || calls[1].Model != "two" || calls[1].Session != "" ||
		calls[1].Prompt != prompts.ModelFallbackPreamble+calls[0].Prompt || calls[1].Workspace != calls[0].Workspace {
		t.Fatalf("calls = %+v", calls)
	}
	out = false
	mu.Unlock()
	events, err := db.Events(t.Context(), task.ID, tasks.ModelFallback)
	if err != nil || len(events) != 1 {
		t.Fatalf("fallback events = %+v, %v", events, err)
	}
	var change models.Fallback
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
	hubtest.NextApproval(t, db, gate.ID)
	// Another task starts on the provider that still has quota.
	hubtest.SubmitRoute(t, h)
	hubtest.WaitForApprovals(t, db, 2)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 || calls[2].Model != "two" || calls[2].Session != "sess-fake-b" || calls[3].Model != "two" || calls[3].Session != "" {
		t.Fatalf("calls = %+v", calls[2:])
	}
}

// A provider that is signed out hands the work over like one without quota. Only when no provider
// is left does the task wait, for a person or for the quota that renews first.
func TestAlternateTakesOverWhenAProviderIsSignedOut(t *testing.T) {
	renews := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
	signedOut := agents.LoginRequired("Please run /login")
	for _, tt := range []struct {
		name   string
		second error
		status tasks.Status
		reason string
		resume time.Time
	}{
		{"the other one works", nil, tasks.AwaitingApproval, "", time.Time{}},
		{"both signed out", signedOut, tasks.Paused, tasks.PauseLoginRequired, time.Time{}},
		{"the other one has no quota", &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: renews}, tasks.Paused, tasks.PauseProviderLimit, renews},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			specs := append(hubtest.Adapters(), manifest.Adapter{Name: "fake-b"})
			h := hub.New(hub.Deps{Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: specs,
				NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
					return hubtest.FuncAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
						switch name {
						case agents.Fake:
							return agents.Result{}, signedOut
						case "fake-b":
							return agents.Result{Output: "done"}, tt.second
						}
						return agents.Result{Output: "check passed"}, nil
					}), nil
				}})
			hubtest.StartHub(t, h)
			config := strings.Replace(sharedConfig("fallback"), `{"id":"review","type":"agent","role":"reviewer","cross_provider":true},`, "", 1)
			config = strings.Replace(config, `"of":["implement","review"],"revise":"implement"`, `"of":["implement"]`, 1)
			if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
				t.Fatal(err)
			}
			task := hubtest.WaitForStatus(t, db, hubtest.SubmitRoute(t, h).ID, tt.status)
			if task.Reason != tt.reason || !task.ResumeAt.Equal(tt.resume) {
				t.Fatalf("task = %s until %v, want %s until %v", task.Reason, task.ResumeAt, tt.reason, tt.resume)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.ModelFallback)
			if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"reason":"login_required"`) || strings.Contains(string(events[0].Data), "resume_at") {
				t.Fatalf("fallback events = %+v, %v", events, err)
			}
		})
	}
}

func TestTaskWaitsWhenEveryAlternateRanOut(t *testing.T) {
	db, agentsFor := hubtest.OpenStore(t), hubtest.NewMemberAgents(false)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(sharedConfig("rotate")), "none", true); err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(time.Hour)
	h.MarkQuota("fake", "", &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: first.Add(time.Hour)})
	h.MarkQuota("fake-b", "", &agents.QuotaError{Scope: agents.QuotaProvider, ResumeAt: first})
	task := hubtest.SubmitRoute(t, h)
	paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(first.UTC().Truncate(time.Millisecond)) || len(agentsFor.All()) != 0 {
		t.Fatalf("paused until %v with %d calls, want %v and none", paused.ResumeAt, len(agentsFor.All()), first)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"exhausted":["fake/one","fake-b/two"]`) {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
}

func TestApplyRepinsQuotaPauseAcrossRestart(t *testing.T) {
	for _, tt := range []struct {
		name string
		role bool
	}{{"models", false}, {"members", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			initial := hubtest.ContinueConfig(1, `,"model":"a"`)
			heldConfig := hubtest.ContinueConfig(1, `,"model":"a","max_turns":5`)
			next := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
			if tt.role {
				initial = strings.Replace(initial, `"profile":"dev"`, `"role":"developer"`, 1)
				initial = strings.Replace(initial, `"profiles":{`, `"team":{"lin":{"profile":"dev","role":"developer","description":"Builds."}},"profiles":{"other":{"adapter":"fake","model":"b","access":"edit","max_continues":1},`, 1)
				heldConfig = strings.Replace(initial, `"team":{`, `"team":{"sam":{"profile":"other","role":"developer","description":"Builds too."},`, 1)
				heldConfig = strings.Replace(heldConfig, `"model":"a"`, `"model":"a","max_turns":5`, 1)
				next = strings.Replace(heldConfig, `"lin":`, `"alex":`, 1)
				next = strings.Replace(next, `"max_turns":5`, `"max_turns":6`, 1)
			}

			db := hubtest.OpenStore(t)
			reset := time.Now().Add(time.Hour).Truncate(time.Millisecond)
			agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
				fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: reset}}},
				hubtest.Reply(hubtest.DoneReport, "b-session", 10),
			)}
			deps := hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
				NewAgent: func(string, agents.Options) (agents.Agent, error) { return agent, nil }}
			first := hub.New(deps)
			var task tasks.Task
			t.Run("publish", func(t *testing.T) {
				hubtest.StartHub(t, first)
				if _, err := first.Publish(ctx, []byte(initial), "none", true); err != nil {
					t.Fatal(err)
				}
				task = hubtest.SubmitDemo(t, first)
				hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
				held, err := first.Apply(ctx, []byte(heldConfig), task.Revision, true, true)
				if err != nil || !slices.Equal(held.Repinned, []string{task.ID}) {
					t.Fatalf("held = %+v, %v", held, err)
				}
				paused, err := db.Get(ctx, task.ID)
				if err != nil || paused.Revision != held.ID || paused.Reason != tasks.PauseProviderLimit || !paused.ResumeAt.Equal(reset) {
					t.Fatalf("pause = %+v, %v", paused, err)
				}
				if err := first.Pause(ctx, "restart"); err != nil {
					t.Fatal(err)
				}
				moved, err := first.Apply(ctx, []byte(next), held.ID, true, true)
				if err != nil || !slices.Equal(moved.Repinned, []string{task.ID}) {
					t.Fatalf("move = %+v, %v", moved, err)
				}
			})
			if t.Failed() {
				return
			}
			restarted := hub.New(deps)
			hubtest.StartHub(t, restarted)
			if err := restarted.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			if calls := agent.Steps(); len(calls) != 2 || calls[1].Model != "b" {
				t.Fatalf("calls = %+v", calls)
			}
		})
	}
}

func TestApplyKeepsEverySpentModelClosedAfterRestart(t *testing.T) {
	ctx := t.Context()
	initial := hubtest.ContinueConfig(1, `,"models":["a","b"]`)
	next := hubtest.ContinueConfig(1, `,"models":["a","b","c"],"max_turns":5`)
	reset := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	db := hubtest.OpenStore(t)
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: reset}}},
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"b": {ResumeAt: reset}}},
		hubtest.Reply(hubtest.DoneReport, "c-session", 10),
	)}
	deps := hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return agent, nil }}
	var task tasks.Task
	t.Run("pause", func(t *testing.T) {
		first := hub.New(deps)
		hubtest.StartHub(t, first)
		if _, err := first.Publish(ctx, []byte(initial), "none", true); err != nil {
			t.Fatal(err)
		}
		task = hubtest.SubmitDemo(t, first)
		hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	})
	if t.Failed() {
		return
	}
	restarted := hub.New(deps)
	hubtest.StartHub(t, restarted)
	moved, err := restarted.Apply(ctx, []byte(next), task.Revision, true, true)
	if err != nil || !slices.Equal(moved.Repinned, []string{task.ID}) {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	if calls := agent.Steps(); len(calls) != 3 || calls[2].Model != "c" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestApplyLetsAModelFallbackFinishTheStep(t *testing.T) {
	cfg := strings.Replace(hubtest.ContinueConfig(1, `,"models":["a","b"]`), `"profiles":{`, `"profiles":{"rev":{"adapter":"fake"},`, 1)
	cfg = strings.Replace(cfg, `"of":["implement"]}`, `"of":["implement"]},{"id":"last","type":"agent","profile":"rev"}`, 1)
	changed := strings.Replace(cfg, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	started, release := make(chan struct{}), make(chan struct{})
	c := hubtest.StartContinueHub(t, cfg, func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 0 {
			close(started)
			<-release
			return fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {}}}, nil
		}
		return hubtest.Reply(hubtest.DoneReport, "s", 1), nil
	})
	task := c.SubmitTask(t, "repo")
	select {
	case <-started:
	case <-time.After(hubtest.Wait):
		close(release)
		t.Fatal("agent did not start")
	}
	moved, err := c.Apply(t.Context(), []byte(changed), task.Revision, true, true)
	close(release)
	if err != nil || len(moved.Repinned) != 1 {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	// The second model ran in the attempt that the publication found running.
	readied, err := c.Db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Ready))
	if calls := c.Agent.Steps(); err != nil || len(readied) != 1 || readied[0].Step != 1 || len(calls) != 2 || calls[1].Model != "b" {
		t.Fatalf("calls = %+v, ready = %+v, %v", calls, readied, err)
	}
}

func TestApplyKeepsASingleModelClosedAfterRestart(t *testing.T) {
	ctx := t.Context()
	config := func(implement string, turns string) string {
		cfg := strings.Replace(hubtest.ContinueConfig(1, `,"model":"`+implement+`"`), `"profiles":{`, `"profiles":{"rev":{"adapter":"fake","model":"a"`+turns+`},`, 1)
		return strings.Replace(cfg, `{"id":"review","type":"approval"`, `{"id":"last","type":"agent","profile":"rev"},{"id":"review","type":"approval"`, 1)
	}
	reset := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	db := hubtest.OpenStore(t)
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
		fake.Config{QuotaByModel: map[string]agents.QuotaError{"a": {ResumeAt: reset}}},
		hubtest.Reply(hubtest.DoneReport, "b-session", 10),
	)}
	deps := hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return agent, nil }}
	var task tasks.Task
	t.Run("publish", func(t *testing.T) {
		first := hub.New(deps)
		hubtest.StartHub(t, first)
		if _, err := first.Publish(ctx, []byte(config("a", "")), "none", true); err != nil {
			t.Fatal(err)
		}
		task = hubtest.SubmitDemo(t, first)
		hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
		if err := first.Pause(ctx, "restart"); err != nil {
			t.Fatal(err)
		}
		// The first step gets a model with quota; the next one keeps the spent one.
		next := strings.Replace(config("b", `,"max_turns":5`), `"model":"b"`, `"model":"b","max_turns":5`, 1)
		if moved, err := first.Apply(ctx, []byte(next), task.Revision, true, true); err != nil || len(moved.Repinned) != 1 {
			t.Fatalf("move = %+v, %v", moved, err)
		}
	})
	if t.Failed() {
		return
	}
	restarted := hub.New(deps)
	hubtest.StartHub(t, restarted)
	if err := restarted.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(hubtest.Wait); ; time.Sleep(10 * time.Millisecond) {
		got, err := db.Get(ctx, task.ID)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("task = %+v, %v", got, err)
		}
		if got.Status == tasks.Paused && got.Step == 1 {
			if !got.ResumeAt.Equal(reset) || len(agent.Steps()) != 2 {
				t.Fatalf("task = %+v, calls = %d", got, len(agent.Steps()))
			}
			return
		}
	}
}

func TestLimitAfterAMoveDuringTheStep(t *testing.T) {
	config := func(implement, turns string) string {
		cfg := strings.Replace(hubtest.ContinueConfig(1, implement), `"profiles":{`, `"profiles":{"rev":{"adapter":"fake"`+turns+`},`, 1)
		return strings.Replace(cfg, `"of":["implement"]}`, `"of":["implement"]},{"id":"last","type":"agent","profile":"rev"}`, 1)
	}
	const turns = `,"max_turns":5`
	for _, tt := range []struct {
		name, implement, next string
		// later changes the authority of a later step only, so the attempt
		// finishes this one on the old profile.
		later  bool
		goesOn string
		// after lists the models called once the daemon restarts.
		after []string
	}{
		{"another model", `,"model":"a"`, `,"model":"b"` + turns, false, "b", []string{"b"}},
		{"new alternate", `,"model":"a"`, `,"models":["a","b"]` + turns, false, "b", []string{"b"}},
		{"new alternate, step unchanged", `,"model":"a"`, `,"models":["a","b"]`, true, "b", []string{"b"}},
		{"every old model spent", `,"models":["a","b"]`, `,"models":["a","b","c"]`, true, "c", []string{"c"}},
		{"fallback cut by the move", `,"models":["a","b"]`, `,"models":["a","b","c"]` + turns, false, "c", []string{"b", "c"}},
		{"nothing with quota", `,"model":"a"`, `,"model":"a"` + turns, false, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			initial, next := config(tt.implement, ""), config(tt.next, "")
			if tt.later {
				next = config(tt.next, turns)
			}
			reset := time.Now().Add(time.Hour).Truncate(time.Millisecond)
			started, release := make(chan struct{}), make(chan struct{})
			db := hubtest.OpenStore(t)
			agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: func(_ string, n int, step agents.Step) (fake.Config, error) {
				if n == 0 {
					close(started)
					<-release
				}
				if step.Model == tt.goesOn {
					return hubtest.Reply(hubtest.DoneReport, "s", 1), nil
				}
				return fake.Config{QuotaByModel: map[string]agents.QuotaError{step.Model: {ResumeAt: reset}}}, nil
			}}
			deps := hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
				NewAgent: func(string, agents.Options) (agents.Agent, error) { return agent, nil }}
			var task tasks.Task
			t.Run("publish", func(t *testing.T) {
				first := hub.New(deps)
				hubtest.StartHub(t, first)
				if _, err := first.Publish(ctx, []byte(initial), "none", true); err != nil {
					t.Fatal(err)
				}
				task = hubtest.SubmitDemo(t, first)
				select {
				case <-started:
				case <-time.After(hubtest.Wait):
					close(release)
					t.Fatal("agent did not start")
				}
				moved, err := first.Apply(ctx, []byte(next), task.Revision, true, true)
				// Nothing is dispatched again until the restart.
				pauseErr := first.Pause(ctx, "restart")
				close(release)
				if err != nil || pauseErr != nil || len(moved.Repinned) != 1 {
					t.Fatalf("move = %v, %v, %v", moved.Repinned, err, pauseErr)
				}
				if tt.goesOn == "" {
					paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
					if paused.Reason != tasks.PauseProviderLimit || !paused.ResumeAt.Equal(reset) || paused.Revision != moved.ID {
						t.Fatalf("pause = %+v", paused)
					}
					return
				}
				hubtest.WaitForStatus(t, db, task.ID, tasks.Ready)
			})
			if t.Failed() || tt.goesOn == "" {
				return
			}
			before := len(agent.Steps())
			restarted := hub.New(deps)
			hubtest.StartHub(t, restarted)
			if err := restarted.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			var called []string
			for _, step := range agent.Steps()[before:] {
				called = append(called, step.Model)
			}
			if !slices.Equal(called, tt.after) {
				t.Fatalf("models after the restart = %v, want %v", called, tt.after)
			}
		})
	}
}
