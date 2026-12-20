package hub

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
)

func TestLedgerCapturesStepUsageAndKeepsUnknown(t *testing.T) {
	var l attemptLedger
	started := time.Unix(100, 0).UTC()
	u0 := l.endStep(agents.Result{}, 0, "plan", "a", "fake", started, time.Second)
	if u0.TokensIn != nil || u0.CostMicroUSD != nil || u0.Member != "a" || u0.Step != 0 || u0.StepID != "plan" {
		t.Fatalf("unknown step usage = %+v", u0)
	}
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 3, TokensOut: 1}})
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2}})
	u1 := l.endStep(agents.Result{}, 1, "impl", "a", "fake", started.Add(time.Second), 2*time.Second)
	if u1.TokensIn == nil || *u1.TokensIn != 5 || u1.TokensOut == nil || *u1.TokensOut != 2 || u1.CostMicroUSD != nil {
		t.Fatalf("streamed step usage = %+v", u1)
	}
	u2 := l.endStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 7, Cost: agents.Cost{Known: true, MicroUSD: 9}}}, 2, "review", "b", "fake", started.Add(3*time.Second), 3*time.Second)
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
	l.endStep(agents.Result{SessionID: "final"}, 0, "impl", "a", "fake", time.Unix(1, 0), time.Second)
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

func TestFreshSessionDoesNotRecordProviderSession(t *testing.T) {
	l := attemptLedger{profile: "a", fresh: true}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "streamed"})
	l.endStep(agents.Result{SessionID: "result"}, 0, "a", "a", "fake", time.Now(), 0)
	if got := l.sessionToKeep(); got != "" {
		t.Fatal(got)
	}
}
