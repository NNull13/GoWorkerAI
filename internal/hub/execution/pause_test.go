package execution_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestLoginFailurePausesUntilOperatorResumes(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fail  error
		exit  int
		probe agents.AuthState
	}{
		{"adapter reports login", agents.LoginRequired("Please run /login"), -1, agents.AuthSignedIn},
		{"probe finds signed out", errors.New("exit status 1"), -1, agents.AuthSignedOut},
		{"nonzero exit with signed out probe", nil, 1, agents.AuthSignedOut},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			var runs atomic.Int32
			h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
				ProviderProbes: map[string]func(context.Context) agents.Connection{"fake": func(context.Context) agents.Connection {
					return agents.Connection{Installed: true, Auth: tt.probe}
				}},
				NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
					if name == checks.Adapter {
						return fake.New(fake.Config{}), nil
					}
					return hubtest.FuncAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
						if runs.Add(1) == 1 {
							return agents.Result{ExitCode: tt.exit}, tt.fail
						}
						return agents.Result{Message: "done"}, nil
					}), nil
				}})
			hubtest.StartHub(t, h)
			hubtest.PublishConfig(t, h, hubtest.RunConfig)
			task := hubtest.SubmitDemo(t, h)
			paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
			if paused.Reason != tasks.PauseLoginRequired || !paused.ResumeAt.IsZero() {
				t.Fatalf("paused task = %+v", paused)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.EventKind(tasks.Paused))
			if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"quota_reason":"login_required"`) || strings.Contains(string(events[0].Data), "resume_at") {
				t.Fatalf("pause events = %+v, %v", events, err)
			}
			// Only the operator ends the wait: nothing queues the task on its own.
			h.ResumeQuota(t.Context())
			hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
			if err := h.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			if runs.Load() != 2 {
				t.Fatalf("runs = %d, want 2", runs.Load())
			}
		})
	}
}

func TestUnclassifiedFailureStaysFailedWhenSignedIn(t *testing.T) {
	db := hubtest.OpenStore(t)
	var probes atomic.Int32
	h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		ProviderProbes: map[string]func(context.Context) agents.Connection{"fake": func(context.Context) agents.Connection {
			probes.Add(1)
			return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
		}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checks.Adapter {
				return fake.New(fake.Config{}), nil
			}
			return hubtest.FuncAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
				return agents.Result{ExitCode: -1}, errors.New("exit status 1")
			}), nil
		}})
	hubtest.StartHub(t, h)
	hubtest.PublishConfig(t, h, hubtest.RunConfig)
	task := hubtest.SubmitDemo(t, h)
	failed := hubtest.WaitForStatus(t, db, task.ID, tasks.Failed)
	if probes.Load() != 1 || !strings.Contains(failed.Reason, "exit status 1") {
		t.Fatalf("probes = %d, task = %+v", probes.Load(), failed)
	}
}

func startQuotaHub(t *testing.T, clock *hubtest.Clock, spy *hubtest.QuotaAgents) (*hub.Hub, storage.Store) {
	t.Helper()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}},
		StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: spy.Factory, Now: clock.Now,
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(hubtest.QuotaConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	return h, db
}

func TestQuotaPausesFreesSlotAndResumesWithSession(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &hubtest.QuotaAgents{ResumeAt: clock.Now().Add(2 * time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	// The second task is on another project: the first project's own tasks wait for it.
	first, second := hubtest.SubmitDemo(t, h), hubtest.SubmitDemoOn(t, h, "other")

	paused := hubtest.WaitForStatus(t, db, first.ID, tasks.Paused)
	if !paused.ResumeAt.Equal(spy.ResumeAt) || paused.SessionID != "agent:sess-1" || paused.Reason != tasks.PauseProviderLimit {
		t.Fatalf("paused task = %+v", paused)
	}
	assertQuotaProjection(t, db, clock.Now(), "provider_limit", spy.ResumeAt)
	// The slot is free: the next queued task runs while the first waits.
	hubtest.WaitForStatus(t, db, second.ID, tasks.Succeeded)
	if got, _ := db.Get(t.Context(), first.ID); got.Status != tasks.Paused {
		t.Fatalf("task resumed before its time: %+v", got)
	}

	clock.Advance(2*time.Hour + time.Second)
	h.Intake.Notify.Signal()
	hubtest.WaitForStatus(t, db, first.ID, tasks.Succeeded)

	spy.Mu.Lock()
	defer spy.Mu.Unlock()
	if len(spy.Sessions) != 3 || spy.Sessions[0] != "" || spy.Sessions[1] != "" || spy.Sessions[2] != "sess-1" {
		t.Fatalf("sessions passed to the agent = %q, want [\"\" \"\" \"sess-1\"]", spy.Sessions)
	}
	report, err := h.Usage(t.Context(), 7)
	if err != nil || len(report.Attempts) != 3 {
		t.Fatalf("usage = %+v, %v", report, err)
	}
	for _, row := range report.Attempts {
		if row.TokensIn == nil || row.CostMicroUSD != nil || row.Profile != "agent" || row.Provider != "fake" {
			t.Errorf("usage row = %+v", row)
		}
	}
	if len(report.Totals) != 1 || report.Totals[0].Attempts != 3 || report.Totals[0].UnknownCostAttempts != 3 || report.Totals[0].UnknownAttempts != 0 {
		t.Errorf("totals = %+v", report.Totals)
	}
}

func TestQuotaWithoutResumeTimeWaitsFifteenMinutes(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &hubtest.QuotaAgents{}
	h, db := startQuotaHub(t, clock, spy)
	task := hubtest.SubmitDemo(t, h)
	paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	assertQuotaProjection(t, db, clock.Now(), "retry_window", clock.Now().Add(15*time.Minute))
	if want := clock.Now().Add(15 * time.Minute); !paused.ResumeAt.Equal(want) {
		t.Fatalf("resume at %v, want %v", paused.ResumeAt, want)
	}
}

func TestPolicyChangeWhilePausedHoldsTheTask(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &hubtest.QuotaAgents{ResumeAt: clock.Now().Add(time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	task := hubtest.SubmitDemo(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	active, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(hubtest.QuotaConfig, `"root":"/repo"`, `"root":"/moved"`, 1)
	if _, err := h.Publish(t.Context(), []byte(changed), active.ID, true); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour)
	h.Intake.Notify.Signal()
	deadline := time.Now().Add(hubtest.Wait)
	for {
		got, err := db.Get(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == tasks.Paused && got.Reason == tasks.PauseConfigChanged {
			if got.SessionID == "" {
				t.Fatalf("held task lost its provider session: %+v", got)
			}
			break
		}
		if got.Status.Terminal() || time.Now().After(deadline) {
			t.Fatalf("task = %+v, want held for a repin", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	spy.Mu.Lock()
	defer spy.Mu.Unlock()
	if spy.Runs != 1 {
		t.Fatalf("agent ran %d times, want 1", spy.Runs)
	}
}

func TestCancelPausedTask(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	h, db := startQuotaHub(t, clock, &hubtest.QuotaAgents{})
	task := hubtest.SubmitDemo(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	if err := h.Cancel(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Cancelled)
	rows, err := db.ActiveProviderQuotas(t.Context(), clock.Now())
	if err != nil || len(rows) != 0 {
		t.Fatalf("cancelled projection = %+v, %v", rows, err)
	}
}

func TestUsageReportKeepsUnknownDistinctAndClampsDays(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Now: func() time.Time { return now }})
	if _, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	rev, _ := db.Active(t.Context())
	record := func(started time.Time, in, cost *int64) {
		t.Helper()
		if _, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "w", Project: "p", Signature: hubtest.Signature}); err != nil {
			t.Fatal(err)
		}
		task, err := db.Claim(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		row := storage.StepUsage{Step: 0, StepID: "implement", Member: "agent", Profile: "agent", Provider: "fake", StartedAt: started, Duration: time.Second, TokensIn: in, CostMicroUSD: cost}
		if in != nil {
			row.TokensOut = in
		}
		if err := db.RecordStepUsage(t.Context(), task.ID, task.AttemptID, row); err != nil {
			t.Fatal(err)
		}
		if err := db.Finish(t.Context(), task.ID, task.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	zero, ten := int64(0), int64(10)
	record(now.Add(-time.Hour), &zero, nil)
	record(now.Add(-2*time.Hour), nil, nil)
	record(now.Add(-24*time.Hour), &ten, &ten)
	record(now.AddDate(0, 0, -30), &ten, nil)

	report, err := h.Usage(t.Context(), 0)
	if err != nil || report.Days != 7 || len(report.Attempts) != 3 || len(report.Totals) != 2 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	today := report.Totals[1]
	if today.Day != "2026-03-10" || today.Attempts != 2 || today.UnknownAttempts != 1 || today.TokensIn != 0 || today.UnknownCostAttempts != 2 {
		t.Errorf("today = %+v", today)
	}
	if y := report.Totals[0]; y.Day != "2026-03-09" || y.TokensIn != 10 || y.CostMicroUSD != 10 || y.UnknownAttempts != 0 {
		t.Errorf("yesterday = %+v", y)
	}
	if wide, err := h.Usage(t.Context(), 1000); err != nil || wide.Days != 90 || len(wide.Attempts) != 4 {
		t.Fatalf("wide report = %+v, %v", wide, err)
	}
}

func TestPerStepUsageSkipsCheckAndApprovalAndSplitsProfiles(t *testing.T) {
	const cfgJSON = `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
		"profiles":{
			"writer":{"adapter":"fake"},
			"reviewer":{"adapter":"fake"}
		},
		"workflows":{"two":{"projects":["repo"],"steps":[
			{"id":"write","type":"agent","profile":"writer"},
			{"id":"verify","type":"check"},
			{"id":"review","type":"agent","profile":"reviewer"},
			{"id":"gate","type":"approval","of":["write","verify","review"]}
		]}},
		"approvals":{"timeout":"1h"}
	}`
	clock := &hubtest.Clock{At: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	db := hubtest.OpenStore(t)
	factory := func(name string, _ agents.Options) (agents.Agent, error) {
		if name == checks.Adapter {
			return fake.New(fake.Config{Message: "check ok"}), nil
		}
		return fake.New(fake.Config{Message: "agent ok"}), nil
	}
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}},
		StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: factory, Now: clock.Now,
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(cfgJSON), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "two", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)

	report, err := h.Usage(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Attempts) != 2 {
		t.Fatalf("usage attempts = %+v, want 2 (one per profile)", report.Attempts)
	}
	got := map[string]storage.AttemptUsage{}
	for _, row := range report.Attempts {
		if row.TaskID != task.ID || row.Attempt != 1 || row.Provider != "fake" {
			t.Errorf("unexpected row metadata: %+v", row)
		}
		got[row.Profile] = row
	}
	if _, ok := got["writer"]; !ok {
		t.Errorf("missing writer row: %+v", report.Attempts)
	}
	if _, ok := got["reviewer"]; !ok {
		t.Errorf("missing reviewer row: %+v", report.Attempts)
	}
	if _, ok := got[""]; ok {
		t.Errorf("unexpected empty-profile row: %+v", report.Attempts)
	}
}

func TestFreshSessionQuotaResume(t *testing.T) {
	for _, tt := range []struct{ name, config string }{
		{"step", strings.Replace(hubtest.QuotaConfig, `"id":"implement","type":"agent"`, `"id":"implement","fresh_session":true,"type":"agent"`, 1)},
		{"workflow", strings.Replace(hubtest.QuotaConfig, `"demo":{"projects"`, `"demo":{"fresh_session":true,"projects"`, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
			spy := &hubtest.QuotaAgents{ResumeAt: clock.Now().Add(time.Hour)}
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: spy.Factory, Now: clock.Now})
			hubtest.StartHub(t, h)
			hubtest.PublishConfig(t, h, tt.config)
			task := hubtest.SubmitDemo(t, h)
			paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
			if paused.SessionID != "" {
				t.Fatalf("stored session: %q", paused.SessionID)
			}
			clock.Advance(2 * time.Hour)
			h.Intake.Notify.Signal()
			hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
			spy.Mu.Lock()
			defer spy.Mu.Unlock()
			if len(spy.Sessions) != 2 || spy.Sessions[0] != "" || spy.Sessions[1] != "" {
				t.Fatalf("sessions: %q", spy.Sessions)
			}
		})
	}
}

// A limit can stop a step halfway, also one after an approval. The task goes on by itself on what
// the step had done, and the agent knows that part of the work is there.
func TestUsageLimitHalfwayThroughAStepAfterAnApproval(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	db := hubtest.OpenStore(t)
	ws := &hubtest.AcceptanceWorkspace{Diff: []byte("approved")}
	var mu sync.Mutex
	var asked []string
	h := hub.New(hub.Deps{
		StateDir: t.TempDir(), Store: db, Workspace: ws, Specs: hubtest.Adapters(), Now: clock.Now,
		NewAgent: func(name string, opts agents.Options) (agents.Agent, error) {
			if name != agents.Fake {
				return hubtest.FakeFactory(name, opts)
			}
			return hubtest.FuncAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				if asked = append(asked, step.Prompt); len(asked) == 2 {
					ws.Mu.Lock()
					ws.Diff = []byte("half of the step after")
					ws.Mu.Unlock()
					return agents.Result{}, &agents.QuotaError{ResumeAt: clock.Now().Add(time.Hour), Message: "5-hour limit"}
				}
				return agents.Result{Message: "done", Output: "done"}, nil
			}), nil
		},
	})
	hubtest.StartHub(t, h)
	config := strings.Replace(hubtest.RunConfig, `"of":["implement","verify"]}`, `"of":["implement","verify"]},{"id":"polish","type":"agent","profile":"agent"}`, 1)
	config = strings.Replace(config, `{"adapter":"fake"}`, `{"adapter":"fake","access":"edit"}`, 1)
	hubtest.PublishConfig(t, h, config)
	task := hubtest.AcceptanceSubmit(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	clock.Advance(time.Hour + time.Second)
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)

	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 3 || strings.Contains(asked[1], prompts.ContinuePartial) || !strings.HasPrefix(asked[2], prompts.ModelFallbackPreamble) {
		t.Errorf("asked = %q, want only the last one to say that part of the work is there", asked)
	}
}

func assertQuotaProjection(t *testing.T, db storage.Store, now time.Time, reason string, deadline time.Time) {
	t.Helper()
	rows, err := db.ActiveProviderQuotas(t.Context(), now)
	if err != nil || len(rows) != 1 || rows[0].Provider != "fake" || rows[0].Reason != reason || !rows[0].RenewsAt.Equal(deadline) {
		t.Fatalf("quota projection = %+v, %v", rows, err)
	}
}

func TestQuotaDuringFixAttributesAgent(t *testing.T) {
	db := hubtest.OpenStore(t)
	runs := 0
	h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
		if name == checks.Adapter {
			return fake.New(fake.Config{ExitCode: 1, Message: "failed"}), nil
		}
		runs++
		if runs == 2 {
			return fake.New(fake.Config{Quota: &agents.QuotaError{Message: "limit"}}), nil
		}
		return fake.New(fake.Config{Message: "done"}), nil
	}})
	hubtest.StartHub(t, h)
	cfg := strings.Replace(hubtest.RunConfig, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
	hubtest.PublishConfig(t, h, cfg)
	task := hubtest.SubmitDemo(t, h)
	paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	rows, err := db.ActiveProviderQuotas(t.Context(), time.Now())
	if err != nil || len(rows) != 1 || rows[0].Provider != "fake" || rows[0].Reason != "retry_window" || paused.Step == 0 {
		t.Fatalf("fix pause = %+v, quota = %+v, %v", paused, rows, err)
	}
	changed := strings.Replace(cfg, "fake-check", "updated-check", 1)
	moved, moveErr := h.Apply(t.Context(), []byte(changed), task.Revision, true, true)
	if moveErr != nil || len(moved.Repinned) != 1 {
		t.Fatalf("move = %+v, %v", moved, moveErr)
	}
	held, readErr := db.Get(t.Context(), task.ID)
	if readErr != nil || held.Status != tasks.Paused || !held.ResumeAt.Equal(paused.ResumeAt) {
		t.Fatalf("held = %+v, %v", held, readErr)
	}
}

func TestQuotaResetInThePastWaitsFifteenMinutes(t *testing.T) {
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &hubtest.QuotaAgents{ResumeAt: clock.Now().Add(-time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	task := hubtest.SubmitDemo(t, h)
	paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	if want := clock.Now().Add(providers.DefaultQuotaPause); !paused.ResumeAt.Equal(want) {
		t.Fatalf("resume at %v, want %v", paused.ResumeAt, want)
	}
}

// handoverConfig has two implementers and a reviewer that sends work back. The
// model of a profile names its member, so the test agent can tell them apart.
const handoverConfig = `{
	"apiVersion":"goworker/v1","max_slots":4,
	"projects":{"repo":{"root":"/repo","max_parallel":4,"check":{"argv":["fake-check"]}}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["demo"]}],
	"profiles":{
		"coord":{"adapter":"fake","tools":["task.submit"]},
		"impl-a":{"adapter":"fake","model":"ada","access":"edit"},
		"impl-b":{"adapter":"fake-b","model":"bob","access":"edit"},
		"rev":{"adapter":"fake","model":"lin"}
	},
	"team":{
		"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
		"ada":{"profile":"impl-a","role":"implementer","description":"Implements."},
		"bob":{"profile":"impl-b","role":"implementer","description":"Implements."},
		"lin":{"profile":"rev","role":"reviewer","description":"Reviews."}
	},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","role":"implementer","prompt":"Implement.","check":true,"max_fix_attempts":1},
		{"id":"review","type":"agent","role":"reviewer","prompt":"Review.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]},
			{"name":"findings","type":"string","max_bytes":200}]},
			"rework":{"step":"implement","when":{"field":"verdict","equals":"changes"},"max_rounds":2}},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`

// quotaTeam plays every member of the team. A member with a limit refuses to work
// until the clock reaches it.
type quotaTeam struct {
	clock *hubtest.Clock

	mu         sync.Mutex
	limits     map[string]time.Time
	reviews    []string // the findings of the next reviews; one without any approves
	failChecks int
	held       map[string]chan struct{} // a member waits here before it answers
	calls      []hubtest.MemberCall
}

func newQuotaTeam(reviews ...string) *quotaTeam {
	return &quotaTeam{clock: &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}, limits: map[string]time.Time{}, held: map[string]chan struct{}{}, reviews: reviews}
}

func (q *quotaTeam) spend(member string, hours int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limits[member] = q.clock.Now().Add(time.Duration(hours) * time.Hour)
}

func (q *quotaTeam) hold(member string) (release func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	gate := make(chan struct{})
	q.held[member] = gate
	return sync.OnceFunc(func() { close(gate) })
}

func (q *quotaTeam) factory(name string, _ agents.Options) (agents.Agent, error) {
	if name == checks.Adapter {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.failChecks > 0 {
			q.failChecks--
			return fake.New(fake.Config{Message: "check failed", ExitCode: 1}), nil
		}
		return fake.New(fake.Config{Message: "check ok"}), nil
	}
	return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
		member := step.Model
		q.mu.Lock()
		q.calls = append(q.calls, hubtest.MemberCall{Task: filepath.Base(step.Workspace), Member: member, Step: step})
		gate, until := q.held[member], q.limits[member]
		q.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return agents.Result{ExitCode: -1}, ctx.Err()
			}
		}
		if until.After(q.clock.Now()) {
			return agents.Result{ExitCode: -1}, &agents.QuotaError{ResumeAt: until}
		}
		if step.Output == nil {
			return fake.New(hubtest.Implemented()).Run(ctx, step, sink)
		}
		q.mu.Lock()
		verdict, findings := "approve", ""
		if len(q.reviews) > 0 {
			verdict, findings, q.reviews = "changes", q.reviews[0], q.reviews[1:]
		}
		q.mu.Unlock()
		return fake.New(hubtest.Verdict(verdict, findings)).Run(ctx, step, sink)
	}), nil
}

// ran lists who the task ran on, in order.
func (q *quotaTeam) ran(task string) (members []string) {
	for _, call := range q.of(task) {
		members = append(members, call.Member)
	}
	return members
}

func (q *quotaTeam) of(task string) []hubtest.MemberCall {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(q.calls), func(call hubtest.MemberCall) bool { return call.Task != task })
}

func (q *quotaTeam) wantRan(t *testing.T, task string, want ...string) {
	t.Helper()
	if got := q.ran(task); !slices.Equal(got, want) {
		t.Fatalf("the task ran on %v, want %v", got, want)
	}
}

func (q *quotaTeam) waitForCall(t *testing.T, task string, n int) hubtest.MemberCall {
	t.Helper()
	deadline := time.Now().Add(hubtest.Wait)
	for {
		if calls := q.of(task); len(calls) >= n {
			return calls[n-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("calls = %v, want %d", q.ran(task), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// open starts a hub on the state in dir until stop is called.
func (q *quotaTeam) open(t *testing.T, dir string) (h *hub.Hub, db *sqlite.Store, stop func()) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	h = hub.New(hub.Deps{Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, StateDir: dir, Now: q.clock.Now,
		Specs: append(hubtest.Adapters(), manifest.Adapter{Name: "fake-b"}), NewAgent: q.factory})
	hubtest.Quicken(h)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run hub: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return h, db, stop
}

func (q *quotaTeam) start(t *testing.T, config string) (*hub.Hub, *sqlite.Store) {
	t.Helper()
	h, db, _ := q.open(t, t.TempDir())
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return h, db
}

// waitForPause waits until the task is paused and stays so while the hub looks
// for someone to go on.
func waitForPause(t *testing.T, db storage.Reader, id string) tasks.Task {
	t.Helper()
	hubtest.WaitForStatus(t, db, id, tasks.Paused)
	hubtest.AwaitMaintenance()
	return hubtest.WaitForStatus(t, db, id, tasks.Paused)
}

func TestChangesGoToAnotherMemberWhenTheQuotaEnds(t *testing.T) {
	q := newQuotaTeam("Rename the helper.", "Add a test.")
	h, db := q.start(t, handoverConfig)
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 3) // found out only when the changes reach ada
	release()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	// Ada starts the changes and runs out. Bob does them, and the next ones too.
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob", "lin", "bob", "lin")
	calls := q.of(task.ID)
	if !strings.HasPrefix(calls[3].Step.Prompt, prompts.ModelFallbackPreamble) || !strings.Contains(calls[3].Step.Prompt, "Rename the helper.") {
		t.Errorf("prompt of who takes over = %q", calls[3].Step.Prompt)
	}
	if calls[3].Step.Workspace != calls[0].Step.Workspace || calls[3].Step.Session != "" {
		t.Errorf("who takes over runs in %q with the session %q", calls[3].Step.Workspace, calls[3].Step.Session)
	}
	if rounds := reviewRounds(t, db, task.ID); len(rounds) != 2 {
		t.Errorf("review rounds = %+v, want 2", rounds)
	}
	assigned := hubtest.Assignments(t, db, task.ID)[0]
	if len(assigned) != 4 || assigned[2].Member != "bob" || len(assigned[2].Skipped) != 1 || assigned[2].Skipped[0].Member != "ada" {
		t.Errorf("assignments = %+v", assigned)
	}
}

func TestChangesSkipAMemberKnownToHaveNoQuota(t *testing.T) {
	q := newQuotaTeam("Rename the helper.")
	h, db := q.start(t, handoverConfig)
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 3)
	h.MarkQuota("fake", "ada", &agents.QuotaError{ResumeAt: q.clock.Now().Add(3 * time.Hour)})
	release()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "lin", "bob", "lin")
	prompt := q.of(task.ID)[2].Step.Prompt
	if !strings.HasPrefix(prompt, prompts.HandoverPreamble) || !strings.Contains(prompt, "Rename the helper.") {
		t.Errorf("prompt of who takes over = %q", prompt)
	}
}

func TestQuotaThatEndsInTheMiddleOfAFirstRun(t *testing.T) {
	q := newQuotaTeam()
	q.spend("ada", 3)
	h, db := q.start(t, handoverConfig)
	task := hubtest.SubmitDemo(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "bob", "lin")
}

func TestChangesWaitWhenNobodyIsFree(t *testing.T) {
	q := newQuotaTeam("Rename the helper.")
	h, db := q.start(t, handoverConfig)
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	// Another task fills the only place of bob.
	leave := q.hold("bob")
	releaseAda := q.hold("ada")
	other := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, other.ID, 1)
	third := hubtest.SubmitDemo(t, h)
	if call := q.waitForCall(t, third.ID, 1); call.Member != "bob" {
		t.Fatalf("the third task runs on %s, want bob", call.Member)
	}
	q.spend("ada", 3) // counts from the next call
	releaseAda()
	release()
	paused := waitForPause(t, db, task.ID)
	if want := q.clock.Now().Add(3 * time.Hour); paused.Reason != tasks.PauseProviderLimit || !paused.ResumeAt.Equal(want) {
		t.Fatalf("paused task = %+v, want it to wait until %v", paused, want)
	}
	q.wantRan(t, task.ID, "ada", "lin", "ada")
	// Bob ends the other task, so there is someone now.
	leave()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob", "lin")
}

func TestChangesStayWhenTheQuotaIsBackBeforeAnyoneIsFree(t *testing.T) {
	q := newQuotaTeam("Rename the helper.")
	h, db := q.start(t, handoverConfig)
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 1)
	q.spend("bob", 5)
	release()
	waitForPause(t, db, task.ID)
	q.clock.Advance(time.Hour)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob", "ada", "lin")
}

// Bob keeps the changes although the quota of ada is back while bob works.
func TestChangesDoNotBounceBack(t *testing.T) {
	q := newQuotaTeam("Rename the helper.", "Add a test.")
	h, db := q.start(t, handoverConfig)
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 1)
	leave := q.hold("bob")
	release()
	q.waitForCall(t, task.ID, 4)
	q.clock.Advance(2 * time.Hour)
	hubtest.AwaitMaintenance()
	leave()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob", "lin", "bob", "lin")
}

func TestReviewerNeverGetsTheChanges(t *testing.T) {
	// Both have the same role and may edit. Bob reviews because the work is from ada.
	config := strings.Replace(handoverConfig, `"role":"reviewer","prompt":"Review."`, `"role":"implementer","cross_provider":true,"prompt":"Review."`, 1)
	q := newQuotaTeam("Rename the helper.")
	h, db := q.start(t, config)
	release := q.hold("bob")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 1)
	release()
	waitForPause(t, db, task.ID)
	q.wantRan(t, task.ID, "ada", "bob", "ada")
	q.clock.Advance(time.Hour)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "bob", "ada", "ada", "bob")
}

func TestCancelAroundAHandover(t *testing.T) {
	for _, tt := range []struct {
		name string
		free bool // bob takes the changes before the cancel
	}{{"while it waits", false}, {"while someone else has the changes", true}} {
		t.Run(tt.name, func(t *testing.T) {
			q := newQuotaTeam("Rename the helper.")
			h, db := q.start(t, handoverConfig)
			release := q.hold("lin")
			task := hubtest.SubmitDemo(t, h)
			q.waitForCall(t, task.ID, 2)
			q.spend("ada", 1)
			want := []string{"ada", "lin", "ada", "bob"}
			if tt.free {
				defer q.hold("bob")()
			} else {
				q.spend("bob", 1)
			}
			release()
			q.waitForCall(t, task.ID, 4)
			if !tt.free {
				waitForPause(t, db, task.ID)
			}
			if err := h.Cancel(t.Context(), task.ID); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tasks.Cancelled)
			q.clock.Advance(2 * time.Hour)
			hubtest.AwaitMaintenance()
			q.wantRan(t, task.ID, want...)
			if load := h.MemberLoad(); len(load) != 0 {
				t.Errorf("places held after the cancel = %+v", load)
			}
		})
	}
}

func TestHandoverSurvivesARestart(t *testing.T) {
	for _, tt := range []struct {
		name string
		// down changes the state while no daemon runs.
		down func(*testing.T, *quotaTeam, *sqlite.Store, string)
		want []string
	}{
		{"someone is free after the start", func(_ *testing.T, q *quotaTeam, _ *sqlite.Store, _ string) {
			q.clock.Advance(2 * time.Hour) // the limit of bob ends
		}, []string{"ada", "lin", "ada", "bob", "bob", "lin"}},
		{"the task was already queued for someone else", func(t *testing.T, q *quotaTeam, db *sqlite.Store, id string) {
			q.clock.Advance(2 * time.Hour)
			if err := db.ReadyPaused(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}, []string{"ada", "lin", "ada", "bob", "bob", "lin"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := newQuotaTeam("Rename the helper.")
			dir := t.TempDir()
			h, db, stop := q.open(t, dir)
			if _, err := h.Publish(t.Context(), []byte(handoverConfig), "none", true); err != nil {
				t.Fatal(err)
			}
			release := q.hold("lin")
			task := hubtest.SubmitDemo(t, h)
			q.waitForCall(t, task.ID, 2)
			q.spend("ada", 5)
			q.spend("bob", 2)
			release()
			waitForPause(t, db, task.ID)
			q.wantRan(t, task.ID, "ada", "lin", "ada", "bob")
			stop()

			cold, err := sqlite.Open(filepath.Join(dir, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			tt.down(t, q, cold, task.ID)
			if err := cold.Close(); err != nil {
				t.Fatal(err)
			}
			_, db, _ = q.open(t, dir)
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			q.wantRan(t, task.ID, tt.want...)
		})
	}
}

// The first member has quota again before the last one that worked.
func TestAnyMemberWithQuotaBackGoesOn(t *testing.T) {
	q := newQuotaTeam("Rename the helper.")
	dir := t.TempDir()
	h, db, stop := q.open(t, dir)
	if _, err := h.Publish(t.Context(), []byte(handoverConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	release := q.hold("lin")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 2)
	q.spend("ada", 2)
	q.spend("bob", 5)
	release()
	waitForPause(t, db, task.ID)
	q.clock.Advance(time.Hour)
	waitForPause(t, db, task.ID)
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob")
	stop() // the limits come from the events of the task
	_, db, _ = q.open(t, dir)
	waitForPause(t, db, task.ID)
	q.clock.Advance(time.Hour)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "lin", "ada", "bob", "ada", "lin")
}

func TestRepairGoesToAnotherMember(t *testing.T) {
	q := newQuotaTeam()
	q.failChecks = 2 // the check runs again before the repair that another one does
	h, db := q.start(t, handoverConfig)
	release := q.hold("ada")
	task := hubtest.SubmitDemo(t, h)
	q.waitForCall(t, task.ID, 1)
	q.spend("ada", 3) // counts from the next call, which is the repair
	release()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	q.wantRan(t, task.ID, "ada", "ada", "bob", "lin")
}
