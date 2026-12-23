package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestLedgerCapturesStepUsageAndKeepsUnknown(t *testing.T) {
	var l attemptLedger
	started := time.Unix(100, 0).UTC()
	u0 := l.endStep(agents.Result{}, 0, "plan", "", "a", "fake", "chosen", started, time.Second)
	if u0.TokensIn != nil || u0.CostMicroUSD != nil || u0.Model != "chosen" || u0.Member != "a" || u0.Step != 0 || u0.StepID != "plan" {
		t.Fatalf("unknown step usage = %+v", u0)
	}
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 3, TokensOut: 1}})
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2}})
	u1 := l.endStep(agents.Result{}, 1, "impl", "", "a", "fake", "chosen", started.Add(time.Second), 2*time.Second)
	if u1.TokensIn == nil || *u1.TokensIn != 5 || u1.TokensOut == nil || *u1.TokensOut != 2 || u1.CostMicroUSD != nil {
		t.Fatalf("streamed step usage = %+v", u1)
	}
	u2 := l.endStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 7, Cost: agents.Cost{Known: true, MicroUSD: 9}}}, 2, "review", "", "b", "fake", "chosen", started.Add(3*time.Second), 3*time.Second)
	if u2.Member != "b" || u2.TokensIn == nil || *u2.TokensIn != 7 || u2.CostMicroUSD == nil || *u2.CostMicroUSD != 9 {
		t.Fatalf("result step usage = %+v", u2)
	}
	pending := l.takePendingUsage()
	if len(pending) != 3 || len(l.takePendingUsage()) != 0 {
		t.Fatalf("pending = %+v", pending)
	}
}

func TestLedgerSessions(t *testing.T) {
	l := attemptLedger{resume: sessionRef{"a", "old"}, profile: "a"}
	if l.takeSession("a") != "old" || l.takeSession("a") != "" {
		t.Fatal("resume session must be handed out once")
	}
	if l.sessionToKeep() != "a:old" {
		t.Fatalf("kept %q, want the session handed to the agent", l.sessionToKeep())
	}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "new"})
	if l.sessionToKeep() != "a:new" {
		t.Fatalf("kept %q, want the newest session", l.sessionToKeep())
	}
	l.endStep(agents.Result{SessionID: "final"}, 0, "impl", "", "a", "fake", "chosen", time.Unix(1, 0), time.Second)
	if l.sessionToKeep() != "a:final" {
		t.Fatalf("kept %q, want the result session", l.sessionToKeep())
	}
}

func TestFreshLogPathSkipsExistingLogs(t *testing.T) {
	dir := t.TempDir()
	if got := freshLogPath(dir, "step"); got != filepath.Join(dir, "step.log") {
		t.Fatalf("first = %s", got)
	}
	for _, name := range []string{"step.log", "step.2.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := freshLogPath(dir, "step"); got != filepath.Join(dir, "step.3.log") {
		t.Fatalf("next = %s", got)
	}
}

func TestSessionProfileMismatchRetainsReference(t *testing.T) {
	l := attemptLedger{resume: sessionRef{"review", "id"}}
	if got := l.takeSession("implement"); got != "" {
		t.Fatal(got)
	}
	if got := l.takeSession("review"); got != "id" {
		t.Fatal(got)
	}
}

func TestModelFallbackDiscardsOnlyThatProfilesSessions(t *testing.T) {
	ledger := attemptLedger{
		resume:  sessionRef{"review", "review-session"},
		taken:   sessionRef{"edit/a", "old-session"},
		session: sessionRef{"edit/a", "latest-session"},
	}
	ledger.discardProfileSessions("edit")
	if ledger.sessionToKeep() != "" || ledger.takeSession("review") != "review-session" {
		t.Fatalf("sessions after fallback = %+v", ledger)
	}
}

func TestFreshSessionDoesNotRecordProviderSession(t *testing.T) {
	l := attemptLedger{profile: "a", fresh: true}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "streamed"})
	l.endStep(agents.Result{SessionID: "result"}, 0, "a", "", "a", "fake", "chosen", time.Now(), 0)
	if got := l.sessionToKeep(); got != "" {
		t.Fatal(got)
	}
}

func TestLedgerUnknownCachePreservesInput(t *testing.T) {
	var ledger attemptLedger
	row := ledger.endStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 5, CacheUnknown: true}}, 0, "a", "", "a", "codex", "chosen", time.Now(), 0)
	if row.TokensIn == nil || *row.TokensIn != 5 || row.Cached != nil {
		t.Fatalf("usage = %+v", row)
	}
}

func TestUsageEventSplitAndOrdinals(t *testing.T) {
	ctx := context.Background()
	db := openTestStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	output := attemptOutput{hub: New(Deps{Store: db}), task: task}
	for _, usage := range []agents.Usage{{Known: true, TokensIn: 9, Cached: 4}, {Known: true, TokensIn: 9, CacheUnknown: true}, {}} {
		output.usage = &usageObservation{stepID: "step", usage: usage, promptBytes: 42, fixAttempt: 2, continuation: 1}
		output.flushUsage(ctx)
	}
	events, err := db.Events(ctx, task.ID, tasks.AgentUsage)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	for i, event := range events {
		var data struct {
			PromptBytes  int            `json:"prompt_bytes"`
			FixAttempt   int            `json:"fix_attempt"`
			Continuation int            `json:"continuation"`
			Usage        map[string]any `json:"usage"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		fresh, ok := data.Usage["tokens_fresh"]
		if data.PromptBytes != 42 || data.FixAttempt != 2 || data.Continuation != 1 || ok != (i == 0) || (ok && fresh != float64(5)) {
			t.Fatalf("event %d: %+v", i, data)
		}
	}
}

func TestQuotaResetInThePastWaitsFifteenMinutes(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	spy := &quotaAgents{resumeAt: clock.Now().Add(-time.Hour)}
	h, db := startQuotaHub(t, clock, spy)
	task := submitDemo(t, h)
	paused := waitForStatus(t, db, task.ID, tasks.Paused)
	if want := clock.Now().Add(defaultQuotaPause); !paused.ResumeAt.Equal(want) {
		t.Fatalf("resume at %v, want %v", paused.ResumeAt, want)
	}
}
