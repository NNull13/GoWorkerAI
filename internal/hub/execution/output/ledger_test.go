package output

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

func TestSessionRef(t *testing.T) {
	for _, input := range []string{"", "legacy", ":id", "p:"} {
		if got := ParseSession(input); got != (SessionRef{}) {
			t.Errorf("parseSessionRef(%q) = %#v", input, got)
		}
	}
	for _, ref := range []SessionRef{{"p", "id"}, {"p", "abc:def"}, {"modern/vendor/model:version", "uuid"}} {
		if got := ParseSession(ref.String()); got != ref {
			t.Errorf("round trip %q = %+v, want %+v", ref.String(), got, ref)
		}
	}
	if got := (SessionRef{Profile: "p"}).String(); got != "" {
		t.Errorf("empty id encoded as %q", got)
	}
}

func TestRevisionSessionID(t *testing.T) {
	for _, tt := range []struct {
		name, checkpoint, profile, member, want string
	}{
		{"match", "dev:ada:sess-1", "dev", "ada", "sess-1"},
		{"provider id may contain colons", "dev:ada:a:b", "dev", "ada", "a:b"},
		{"profile mismatch", "dev:ada:sess-1", "other", "ada", ""},
		{"member mismatch", "dev:ada:sess-1", "dev", "bob", ""},
		{"profile step without member", "dev:dev:sess-1", "dev", "dev", "sess-1"},
		{"malformed without member", "dev:sess-1", "dev", "ada", ""},
		{"malformed without profile", "sess-1", "dev", "ada", ""},
		{"empty member segment", "dev::sess-1", "dev", "ada", ""},
		{"empty id segment", "dev:ada:", "dev", "ada", ""},
		{"empty ref", "", "dev", "ada", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := RevisionSession(tt.checkpoint, tt.profile, tt.member); got != tt.want {
				t.Errorf("revisionSessionID(%q, %q, %q) = %q, want %q", tt.checkpoint, tt.profile, tt.member, got, tt.want)
			}
		})
	}
}

func TestLedgerCapturesStepUsageAndKeepsUnknown(t *testing.T) {
	var l Ledger
	started := time.Unix(100, 0).UTC()
	u0 := l.EndStep(agents.Result{}, 0, "plan", "", "a", "fake", "chosen", "", started, time.Second)
	if u0.TokensIn != nil || u0.CostMicroUSD != nil || u0.Model != "chosen" || u0.Member != "a" || u0.Step != 0 || u0.StepID != "plan" {
		t.Fatalf("unknown step usage = %+v", u0)
	}
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 3, TokensOut: 1}})
	l.observe(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 5, TokensOut: 2}})
	u1 := l.EndStep(agents.Result{}, 1, "impl", "", "a", "fake", "chosen", "", started.Add(time.Second), 2*time.Second)
	if u1.TokensIn == nil || *u1.TokensIn != 5 || u1.TokensOut == nil || *u1.TokensOut != 2 || u1.CostMicroUSD != nil {
		t.Fatalf("streamed step usage = %+v", u1)
	}
	u2 := l.EndStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 7, Cost: agents.Cost{Known: true, MicroUSD: 9}}}, 2, "review", "", "b", "fake", "chosen", "", started.Add(3*time.Second), 3*time.Second)
	if u2.Member != "b" || u2.TokensIn == nil || *u2.TokensIn != 7 || u2.CostMicroUSD == nil || *u2.CostMicroUSD != 9 {
		t.Fatalf("result step usage = %+v", u2)
	}
	pending := l.TakePendingUsage()
	if len(pending) != 3 || len(l.TakePendingUsage()) != 0 {
		t.Fatalf("pending = %+v", pending)
	}
}

func TestLedgerSessions(t *testing.T) {
	l := Ledger{Resume: SessionRef{"a", "old"}, Profile: "a"}
	if l.TakeSession("a") != "old" || l.TakeSession("a") != "" {
		t.Fatal("resume session must be handed out once")
	}
	if l.SessionToKeep() != "a:old" {
		t.Fatalf("kept %q, want the session handed to the agent", l.SessionToKeep())
	}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "new"})
	if l.SessionToKeep() != "a:new" {
		t.Fatalf("kept %q, want the newest session", l.SessionToKeep())
	}
	l.EndStep(agents.Result{SessionID: "final"}, 0, "impl", "", "a", "fake", "chosen", "", time.Unix(1, 0), time.Second)
	if l.SessionToKeep() != "a:final" {
		t.Fatalf("kept %q, want the result session", l.SessionToKeep())
	}
}

func TestSessionProfileMismatchRetainsReference(t *testing.T) {
	l := Ledger{Resume: SessionRef{"review", "id"}}
	if got := l.TakeSession("implement"); got != "" {
		t.Fatal(got)
	}
	if got := l.TakeSession("review"); got != "id" {
		t.Fatal(got)
	}
}

func TestModelFallbackDiscardsOnlyThatProfilesSessions(t *testing.T) {
	ledger := Ledger{
		Resume:  SessionRef{"review", "review-session"},
		taken:   SessionRef{"edit/a", "old-session"},
		session: SessionRef{"edit/a", "latest-session"},
	}
	ledger.DiscardProfileSessions("edit")
	if ledger.SessionToKeep() != "" || ledger.TakeSession("review") != "review-session" {
		t.Fatalf("sessions after fallback = %+v", ledger)
	}
}

func TestFreshSessionDoesNotRecordProviderSession(t *testing.T) {
	l := Ledger{Profile: "a", Fresh: true}
	l.observe(agents.Event{Kind: agents.EventSession, SessionID: "streamed"})
	l.EndStep(agents.Result{SessionID: "result"}, 0, "a", "", "a", "fake", "chosen", "", time.Now(), 0)
	if got := l.SessionToKeep(); got != "" {
		t.Fatal(got)
	}
}

func TestLedgerUnknownCachePreservesInput(t *testing.T) {
	var ledger Ledger
	row := ledger.EndStep(agents.Result{Usage: agents.Usage{Known: true, TokensIn: 5, CacheUnknown: true}}, 0, "a", "", "a", "codex", "chosen", "", time.Now(), 0)
	if row.TokensIn == nil || *row.TokensIn != 5 || row.Cached != nil {
		t.Fatalf("usage = %+v", row)
	}
}
