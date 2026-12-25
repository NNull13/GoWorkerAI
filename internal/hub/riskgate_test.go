package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func patchOf(name string, added ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n-old\n", name, name, name, name, len(added))
	for _, line := range added {
		b.WriteString("+" + line + "\n")
	}
	return b.String()
}

const cleanPatch = "diff --git a/internal/app/app.go b/internal/app/app.go\n--- a/internal/app/app.go\n+++ b/internal/app/app.go\n@@ -1 +1 @@\n-old\n+new\n"

// judgeConfig is implement (with its check), a read-only review whose handoff
// the approval reads as its judge, and the approval. gate adds fields to the
// approval step; rails adds workflow rails.
func judgeConfig(gate, rails string) string {
	return `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],` + rails + `"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]},
			{"name":"needs_human","type":"boolean"},
			{"name":"risk_reasons","type":"string","max_bytes":200}]}},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement","judge":"review"` + gate + `}
	]}},
	"approvals":{"timeout":"1h"}
}`
}

func judged(verdict string, needsHuman bool, reasons string) fake.Config {
	return reply(fmt.Sprintf("Reviewed.\n```json\n{\"verdict\":%q,\"needs_human\":%v,\"risk_reasons\":%q}\n```", verdict, needsHuman, reasons), "", 1)
}

// alternate answers implement and review in turn, for any number of rounds.
func alternate(review fake.Config) invocationScript {
	return func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n%2 == 0 {
			return implemented(), nil
		}
		return review, nil
	}
}

type gateEvent struct {
	ApprovalID string               `json:"approval_id"`
	Policy     string               `json:"policy"`
	Outcome    string               `json:"outcome"`
	Facts      []string             `json:"facts"`
	Judge      *workflows.Judgement `json:"judge"`
	Reason     string               `json:"reason"`
	Actor      tasks.Actor          `json:"actor"`
}

func gateEvents(t *testing.T, db storage.Reader, id string, kind tasks.EventKind) []gateEvent {
	t.Helper()
	events, err := db.Events(t.Context(), id, kind)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]gateEvent, len(events))
	for i, event := range events {
		if len(event.Data) > maxRiskEventBytes {
			t.Fatalf("%s event is %d bytes", kind, len(event.Data))
		}
		if err := json.Unmarshal(event.Data, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func approvalRisk(t *testing.T, approval tasks.Approval) riskReport {
	t.Helper()
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	var report riskReport
	if err := json.Unmarshal(subject.Risk, &report); err != nil {
		t.Fatalf("approval subject risk = %s: %v", subject.Risk, err)
	}
	return report
}

func TestRiskGateApprovesWithoutAPerson(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		script       invocationScript
		wantPolicy   string
		wantJudge    bool
	}{
		{"judge approves a clean checked change", judgeConfig("", ""), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, true},
		{"never approves what by_risk would ask about", judgeConfig(`,"policy":"never"`, ""), alternate(judged("approve", false, "")), workflows.ApprovalNever, true},
		{"confined run without a judge", strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
			`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHubOn(t, tt.config, tt.script, cleanPatch, func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			done := waitForStatus(t, c.db, task.ID, tasks.Succeeded)
			if done.Delivery == nil || done.Delivery.Branch != "goworker/"+task.ID {
				t.Fatalf("delivery = %+v, want branch goworker/%s", done.Delivery, task.ID)
			}
			auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto)
			if len(auto) != 1 || auto[0].Outcome != workflows.GateApprove || auto[0].Policy != tt.wantPolicy || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 0 {
				t.Fatalf("approval_auto = %+v", auto)
			}
			if (auto[0].Judge != nil) != tt.wantJudge || (tt.wantJudge && auto[0].Judge.Verdict != "approve") {
				t.Fatalf("approval_auto judge = %+v", auto[0].Judge)
			}
			approval, err := c.db.Approval(t.Context(), auto[0].ApprovalID)
			if err != nil || approval.State != tasks.Approved {
				t.Fatalf("approval = %+v, %v", approval, err)
			}
			approved, err := c.db.Events(t.Context(), task.ID, tasks.ApprovalApproved)
			if err != nil || len(approved) != 1 || !strings.Contains(string(approved[0].Data), `"reason":"auto:`+tt.wantPolicy+`"`) {
				t.Fatalf("approval_approved = %+v, %v", approved, err)
			}
		})
	}
}

// listingStore lists the pending approvals while an automatic decision is
// being taken, as a client that polls would.
type listingStore struct {
	*sqlite.Store
	list   func() ([]tasks.Approval, error)
	listed chan []tasks.Approval
}

func (s *listingStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	if event.Kind == tasks.ApprovalAuto {
		go func() {
			approvals, err := s.list()
			if err != nil {
				approvals = []tasks.Approval{{ID: err.Error()}}
			}
			s.listed <- approvals
		}()
		// A listing that does not wait for the decision ends well before this.
		time.Sleep(50 * time.Millisecond)
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestPendingApprovalsLeaveOutAnAutomaticDecision(t *testing.T) {
	store := &listingStore{listed: make(chan []tasks.Approval, 1)}
	c := startContinueHubOn(t, judgeConfig("", ""), alternate(judged("approve", false, "")), cleanPatch, func(db storage.Store) storage.Store {
		store.Store = db.(*sqlite.Store)
		return store
	})
	store.list = func() ([]tasks.Approval, error) { return c.PendingApprovals(context.Background()) }
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	if listed := <-store.listed; len(listed) != 0 {
		t.Fatalf("pending approvals during the automatic decision = %+v, want none", listed)
	}
}

func TestRiskGateAsksAPerson(t *testing.T) {
	// A confined run whose approval names no judge.
	undeclared := strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
		`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1)
	for _, tt := range []struct {
		name, config, diff string
		script             invocationScript
		wantWhy            []string
	}{
		{"rails require a person", judgeConfig("", `"rails":{"paths":{"require_approval":["internal/storage/**"]}},`),
			patchOf("internal/storage/db.go", "x"), alternate(judged("approve", false, "")),
			[]string{"require paths.require_approval: internal/storage/db.go matches internal/storage/**"}},
		{"judge asks for a person", judgeConfig("", ""), cleanPatch, alternate(judged("approve", true, "touches sign-in")),
			[]string{"the judge asks for a person: touches sign-in"}},
		{"judge asks for changes", judgeConfig("", ""), cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
		{"policy always behaves as before", judgeConfig(`,"policy":"always"`, ""), cleanPatch, alternate(judged("approve", false, "")),
			[]string{"the approval policy is always"}},
		{"no judge and not confined", strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1), cleanPatch, alternate(judged("approve", false, "")),
			[]string{"no judge, and the run was not confined"}},
		{"undeclared reviewer asks for changes", undeclared, cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
		{"undeclared reviewer asks for a person", undeclared, cleanPatch, alternate(judged("approve", true, "touches sign-in")),
			[]string{"the judge asks for a person: touches sign-in"}},
		{"undeclared reviewer objects under never", strings.Replace(undeclared, `"type":"approval"`, `"type":"approval","policy":"never"`, 1), cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHubOn(t, tt.config, tt.script, tt.diff, func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
			approval := soleApproval(t, c.db)
			report := approvalRisk(t, approval)
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
			if auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto); len(auto) != 0 {
				t.Fatalf("approval_auto = %+v, want none", auto)
			}
		})
	}
}

// humanApproval waits for the task's pending approval that follows the
// given number of revisions.
func humanApproval(t *testing.T, db storage.Reader, id string, revisions int) tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		items, err := db.Approvals(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		task, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && items[0].Revisions == revisions && task.Status == tasks.AwaitingApproval {
			return items[0]
		}
		if task.Status.Terminal() || time.Now().After(deadline) {
			t.Fatalf("task = %+v, approvals = %+v, want one after %d revisions", task, items, revisions)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRiskGateSendsABlockedChangeBackThenWaitsForAForcedApproval(t *testing.T) {
	secret := patchOf("internal/app/app.go", `key := "AKIAABCDEFGHIJKLMNOP"`)
	c := startContinueHubOn(t, judgeConfig(`,"policy":"never","max_revisions":1`, ""), alternate(judged("approve", false, "")), secret,
		func(db storage.Store) storage.Store { return db })
	task := c.submit(t, "repo")
	// The first approval went back to the work; the second waits for a person.
	approval := humanApproval(t, c.db, task.ID, 1)
	calls := c.agent.steps()
	if len(calls) != 4 || !strings.Contains(calls[2].Prompt, "The hub's rails block this change") || strings.Contains(calls[2].Prompt, "AKIA") {
		t.Fatalf("invocations = %d, revised prompt = %q", len(calls), calls[min(2, len(calls)-1)].Prompt)
	}
	const railed = "What the rules blocked (JSON list, oldest first):\n[\"The hub's rails block this change"
	for i, call := range calls {
		if got := strings.Contains(call.Prompt, railed); got != (i == 3) {
			t.Errorf("invocation %d says what the rules blocked = %t", i, got)
		}
	}
	report := approvalRisk(t, approval)
	if !report.blocked() || report.Outcome != workflows.GateHuman ||
		!slices.Equal(report.Why, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("risk = %+v", report)
	}
	auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto)
	if len(auto) != 1 || auto[0].Outcome != workflows.GateRequestChanges || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 1 {
		t.Fatalf("approval_auto = %+v, want only the automatic revision", auto)
	}

	ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator})
	_, err := c.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "  ")
	var hubErr *Error
	if !errors.As(err, &hubErr) || hubErr.Kind != ReasonRequired {
		t.Fatalf("approve without a reason = %v, want %v", err, ReasonRequired)
	}
	if forced := gateEvents(t, c.db, task.ID, tasks.ApprovalForced); len(forced) != 0 {
		t.Fatalf("approval_forced before the decision = %+v", forced)
	}
	if _, err := c.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "test fixture key"); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	forced := gateEvents(t, c.db, task.ID, tasks.ApprovalForced)
	if len(forced) != 1 || forced[0].ApprovalID != approval.ID || forced[0].Reason != "test fixture key" || forced[0].Actor.Kind != tasks.ActorOperator ||
		!slices.Equal(forced[0].Facts, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("approval_forced = %+v", forced)
	}
}

// Without the denied paths nothing of the work is left, so the gate does not
// send it back.
func TestRiskGateAsksAPersonWhenTheWholeChangeIsDenied(t *testing.T) {
	workflow := patchOf(".github/workflows/ci.yml", "on: push")
	for _, tt := range []struct {
		name, diff    string
		wantRevisions int
	}{
		{"whole change", workflow, 0},
		{"part of the change", workflow + cleanPatch, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHubOn(t, judgeConfig(`,"max_revisions":1`, ""), alternate(judged("approve", false, "")), tt.diff,
				func(db storage.Store) storage.Store { return db })
			approval := humanApproval(t, c.db, c.submit(t, "repo").ID, tt.wantRevisions)
			if report := approvalRisk(t, approval); !report.blocked() || report.Outcome != workflows.GateHuman {
				t.Fatalf("risk = %+v, want a person to decide on the block", report)
			}
		})
	}
}

func TestFailureNamesTheRailsThatLeftNothing(t *testing.T) {
	var c *continueHub
	ready := make(chan struct{})
	c = startContinueHubOn(t, judgeConfig("", ""), func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 2 {
			<-ready
			ws := c.ws.(*acceptanceWorkspace)
			ws.mu.Lock()
			ws.diff = nil
			ws.mu.Unlock()
		}
		return alternate(judged("approve", false, ""))("", n, agents.Step{})
	}, patchOf("app.go", `key := "AKIAABCDEFGHIJKLMNOP"`), func(db storage.Store) storage.Store { return db })
	close(ready)
	failed := waitForStatus(t, c.db, c.submit(t, "repo").ID, tasks.Failed)
	for _, want := range []string{"no_changes: nothing is left without what the rails block; step implement;", "AWS access key in app.go"} {
		if !strings.Contains(failed.Reason, want) {
			t.Errorf("reason = %q, want %q in it", failed.Reason, want)
		}
	}
}

func TestRiskGateAppliesRailsNarrowedAfterAdmission(t *testing.T) {
	for _, tt := range []struct {
		name, rails   string
		wantRevisions int
		wantWhy       []string
	}{
		{"require", `"rails":{"paths":{"require_approval":["internal/storage/**"]}},`, 0,
			[]string{"require paths.require_approval: internal/storage/db.go matches internal/storage/**"}},
		{"block", `"rails":{"diff":{"max_lines":1}},`, 1,
			[]string{"block diff.max_lines: 2 changed lines, more than 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			script := func(_ string, n int, _ agents.Step) (fake.Config, error) {
				if n == 0 {
					<-release
				}
				return alternate(judged("approve", false, ""))("", n, agents.Step{})
			}
			config := judgeConfig(`,"max_revisions":1`, "")
			c := startContinueHubOn(t, config, script, patchOf("internal/storage/db.go", "x"), func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			waitForStatus(t, c.db, task.ID, tasks.Running)
			active, err := c.db.Active(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// Narrowing rails needs no confirmation and keeps the running task.
			if _, err := c.Publish(t.Context(), []byte(judgeConfig(`,"max_revisions":1`, tt.rails)), active.ID, false); err != nil {
				t.Fatal(err)
			}
			close(release)
			report := approvalRisk(t, humanApproval(t, c.db, task.ID, tt.wantRevisions))
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
		})
	}
}
