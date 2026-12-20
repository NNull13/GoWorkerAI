package hub

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

const quotaConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}},"other":{"root":"/other"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo","other"],"steps":[
		{"id":"implement","type":"agent","profile":"agent"}
	]}},
	"approvals":{"timeout":"1h"}
}`

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// quotaAgents hits a usage limit on its first run and then succeeds, keeping
// the session each run was asked to continue.
type quotaAgents struct {
	mu       sync.Mutex
	runs     int
	resumeAt time.Time
	sessions []string
}

func (q *quotaAgents) factory(string, agents.Options) (agents.Agent, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.runs++
	cfg := fake.Config{Message: "done", SessionID: "sess-1"}
	if q.runs == 1 {
		cfg.Quota = &agents.QuotaError{ResumeAt: q.resumeAt, Message: "weekly limit"}
	}
	return sessionSpy{inner: fake.New(cfg), seen: q}, nil
}

type sessionSpy struct {
	inner agents.Agent
	seen  *quotaAgents
}

func (s sessionSpy) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	s.seen.mu.Lock()
	s.seen.sessions = append(s.seen.sessions, step.Session)
	s.seen.mu.Unlock()
	return s.inner.Run(ctx, step, sink)
}

func startQuotaHub(t *testing.T, clock *testClock, spy *quotaAgents) (*Hub, storage.Store) {
	t.Helper()
	db := openTestStore(t)
	h := New(Deps{
		Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}},
		StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: spy.factory, Now: clock.Now,
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(quotaConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	return h, db
}

func submitDemo(t *testing.T, h *Hub) tasks.Task {
	t.Helper()
	return submitDemoOn(t, h, "repo")
}

func submitDemoOn(t *testing.T, h *Hub, project string) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestQuotaPausesFreesSlotAndResumesWithSession(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &quotaAgents{resumeAt: clock.Now().Add(2 * time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	// The second task is on another project: the first project's own tasks wait for it.
	first, second := submitDemo(t, h), submitDemoOn(t, h, "other")

	paused := waitForStatus(t, db, first.ID, tasks.PausedQuota)
	if !paused.ResumeAt.Equal(spy.resumeAt) || paused.SessionID != "agent:sess-1" || !strings.Contains(paused.Reason, "weekly limit") {
		t.Fatalf("paused task = %+v", paused)
	}
	assertQuotaProjection(t, db, clock.Now(), "provider_limit", spy.resumeAt)
	// The slot is free: the next queued task runs while the first waits.
	waitForStatus(t, db, second.ID, tasks.Succeeded)
	if got, _ := db.Get(t.Context(), first.ID); got.Status != tasks.PausedQuota {
		t.Fatalf("task resumed before its time: %+v", got)
	}

	clock.Advance(2*time.Hour + time.Second)
	h.notify.signal()
	waitForStatus(t, db, first.ID, tasks.Succeeded)

	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.sessions) != 3 || spy.sessions[0] != "" || spy.sessions[1] != "" || spy.sessions[2] != "sess-1" {
		t.Fatalf("sessions passed to the agent = %q, want [\"\" \"\" \"sess-1\"]", spy.sessions)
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
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &quotaAgents{}
	h, db := startQuotaHub(t, clock, spy)
	task := submitDemo(t, h)
	paused := waitForStatus(t, db, task.ID, tasks.PausedQuota)
	assertQuotaProjection(t, db, clock.Now(), "retry_window", clock.Now().Add(15*time.Minute))
	if want := clock.Now().Add(15 * time.Minute); !paused.ResumeAt.Equal(want) {
		t.Fatalf("resume at %v, want %v", paused.ResumeAt, want)
	}
}

func TestPolicyChangeWhilePausedFailsTheTask(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &quotaAgents{resumeAt: clock.Now().Add(time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	task := submitDemo(t, h)
	waitForStatus(t, db, task.ID, tasks.PausedQuota)
	active, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(quotaConfig, "fake-check", "other-check", 1)
	if _, err := h.Publish(t.Context(), []byte(changed), active.ID, true); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour)
	h.notify.signal()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := db.Get(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == tasks.Failed {
			if got.Reason != ReasonPolicyChanged {
				t.Fatalf("reason = %q", got.Reason)
			}
			break
		}
		if got.Status != tasks.PausedQuota || time.Now().After(deadline) {
			t.Fatalf("task = %+v, want failed", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if spy.runs != 1 {
		t.Fatalf("agent ran %d times, want 1", spy.runs)
	}
}

func TestCancelPausedTask(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	h, db := startQuotaHub(t, clock, &quotaAgents{})
	task := submitDemo(t, h)
	waitForStatus(t, db, task.ID, tasks.PausedQuota)
	if err := h.Cancel(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.Cancelled)
	rows, err := db.ActiveProviderQuotas(t.Context(), clock.Now())
	if err != nil || len(rows) != 0 {
		t.Fatalf("cancelled projection = %+v, %v", rows, err)
	}
}

func TestUsageReportKeepsUnknownDistinctAndClampsDays(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	db := openTestStore(t)
	h := New(Deps{Store: db, Now: func() time.Time { return now }})
	if _, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	rev, _ := db.Active(t.Context())
	record := func(started time.Time, in, cost *int64) {
		t.Helper()
		if _, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "w", Project: "p", Signature: testSignature}); err != nil {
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
	clock := &testClock{now: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	db := openTestStore(t)
	factory := func(name string, _ agents.Options) (agents.Agent, error) {
		if name == checkAdapter {
			return fake.New(fake.Config{Message: "check ok"}), nil
		}
		return fake.New(fake.Config{Message: "agent ok"}), nil
	}
	h := New(Deps{
		Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}},
		StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: factory, Now: clock.Now,
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(cfgJSON), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "two", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)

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
	for _, tc := range []struct{ name, config string }{
		{"step", strings.Replace(quotaConfig, `"id":"implement","type":"agent"`, `"id":"implement","fresh_session":true,"type":"agent"`, 1)},
		{"workflow", strings.Replace(quotaConfig, `"demo":{"projects"`, `"demo":{"fresh_session":true,"projects"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
			spy := &quotaAgents{resumeAt: clock.Now().Add(time.Hour)}
			db := openTestStore(t)
			h := New(Deps{Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: spy.factory, Now: clock.Now})
			startHub(t, h)
			publishConfig(t, h, tc.config)
			task := submitDemo(t, h)
			paused := waitForStatus(t, db, task.ID, tasks.PausedQuota)
			if paused.SessionID != "" {
				t.Fatalf("stored session: %q", paused.SessionID)
			}
			clock.Advance(2 * time.Hour)
			h.notify.signal()
			waitForStatus(t, db, task.ID, tasks.Succeeded)
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if len(spy.sessions) != 2 || spy.sessions[0] != "" || spy.sessions[1] != "" {
				t.Fatalf("sessions: %q", spy.sessions)
			}
		})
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
	db := openTestStore(t)
	runs := 0
	h := New(Deps{Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
		if name == checkAdapter {
			return fake.New(fake.Config{ExitCode: 1, Message: "failed"}), nil
		}
		runs++
		if runs == 2 {
			return fake.New(fake.Config{Quota: &agents.QuotaError{Message: "limit"}}), nil
		}
		return fake.New(fake.Config{Message: "done"}), nil
	}})
	startHub(t, h)
	cfg := strings.Replace(runConfig, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
	publishConfig(t, h, cfg)
	task := submitDemo(t, h)
	paused := waitForStatus(t, db, task.ID, tasks.PausedQuota)
	rows, err := db.ActiveProviderQuotas(t.Context(), time.Now())
	if err != nil || len(rows) != 1 || rows[0].Provider != "fake" || rows[0].Reason != "retry_window" || paused.Step == 0 {
		t.Fatalf("fix pause = %+v, quota = %+v, %v", paused, rows, err)
	}
}
