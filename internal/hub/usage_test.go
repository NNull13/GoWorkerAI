package hub

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
)

func TestLedgerSumsKnownStepsAndKeepsUnknown(t *testing.T) {
	var l attemptLedger
	l.endStep(agents.Result{}, "a", "fake")
	if l.total.Known {
		t.Fatal("a step with no usage made the total known")
	}
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 3, TokensOut: 1}})
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2}})
	l.endStep(agents.Result{}, "a", "fake")
	l.endStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 7, Cost: agents.Cost{Known: true, MicroUSD: 9}}}, "a", "fake")
	got := l.total
	if !got.Known || got.TokensIn != 12 || got.TokensOut != 2 || !got.Cost.Known || got.Cost.MicroUSD != 9 {
		t.Fatalf("total = %+v", got)
	}
}

func TestLedgerSessions(t *testing.T) {
	l := attemptLedger{resume: "old"}
	if l.takeSession() != "old" || l.takeSession() != "" {
		t.Fatal("resume session must be handed out once")
	}
	if l.sessionToKeep() != "old" {
		t.Fatalf("kept %q, want the session handed to the agent", l.sessionToKeep())
	}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "new"})
	if l.sessionToKeep() != "new" {
		t.Fatalf("kept %q, want the newest session", l.sessionToKeep())
	}
	l.endStep(agents.Result{SessionID: "final"}, "a", "fake")
	if l.sessionToKeep() != "final" {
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
