package approval_test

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
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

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
	return hubtest.Reply(fmt.Sprintf("Reviewed.\n```json\n{\"verdict\":%q,\"needs_human\":%v,\"risk_reasons\":%q}\n```", verdict, needsHuman, reasons), "", 1)
}

// alternate answers implement and review in turn, for any number of rounds.
func alternate(review fake.Config) hubtest.InvocationScript {
	return func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n%2 == 0 {
			return hubtest.Implemented(), nil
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
		if len(event.Data) > approval.MaxRiskEventBytes {
			t.Fatalf("%s event is %d bytes", kind, len(event.Data))
		}
		if err := json.Unmarshal(event.Data, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func approvalRisk(t *testing.T, decided tasks.Approval) approval.Risk {
	t.Helper()
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(decided.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	var report approval.Risk
	if err := json.Unmarshal(subject.Risk, &report); err != nil {
		t.Fatalf("approval subject risk = %s: %v", subject.Risk, err)
	}
	return report
}

func TestRiskGateApprovesWithoutAPerson(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		script       hubtest.InvocationScript
		wantPolicy   string
		wantJudge    bool
	}{
		{"judge approves a clean checked change", judgeConfig("", ""), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, true},
		{"never approves what by_risk would ask about", judgeConfig(`,"policy":"never"`, ""), alternate(judged("approve", false, "")), workflows.ApprovalNever, true},
		{"confined run without a judge", strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
			`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := hubtest.StartContinueHubOn(t, tt.config, tt.script, cleanPatch, func(db storage.Store) storage.Store { return db })
			task := c.SubmitTask(t, "repo")
			done := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
			if done.Delivery == nil || done.Delivery.Branch != "goworker/"+task.ID {
				t.Fatalf("delivery = %+v, want branch goworker/%s", done.Delivery, task.ID)
			}
			auto := gateEvents(t, c.Db, task.ID, tasks.ApprovalAuto)
			if len(auto) != 1 || auto[0].Outcome != workflows.GateApprove || auto[0].Policy != tt.wantPolicy || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 0 {
				t.Fatalf("approval_auto = %+v", auto)
			}
			if (auto[0].Judge != nil) != tt.wantJudge || (tt.wantJudge && auto[0].Judge.Verdict != "approve") {
				t.Fatalf("approval_auto judge = %+v", auto[0].Judge)
			}
			item, err := c.Db.Approval(t.Context(), auto[0].ApprovalID)
			if err != nil || item.State != tasks.Approved {
				t.Fatalf("approval = %+v, %v", item, err)
			}
			approved, err := c.Db.Events(t.Context(), task.ID, tasks.ApprovalApproved)
			if err != nil || len(approved) != 1 || !strings.Contains(string(approved[0].Data), `"reason":"auto:`+tt.wantPolicy+`"`) {
				t.Fatalf("approval_approved = %+v, %v", approved, err)
			}
		})
	}
}

// pollingStore runs poll while an automatic decision is being taken, as a
// client that polls would.
type pollingStore struct {
	*sqlite.Store
	poll func()
}

func (s *pollingStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	if event.Kind == tasks.ApprovalAuto {
		go s.poll()
		// A poll that does not wait for the decision ends well before this.
		time.Sleep(50 * time.Millisecond)
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestPollsLeaveOutAnAutomaticDecision(t *testing.T) {
	type answer struct {
		approvals []tasks.Approval
		full      []storage.FullProject
		err       error
	}
	polled := make(chan answer, 2) // one for each task
	store := new(pollingStore)
	c := hubtest.StartContinueHubOn(t, judgeConfig("", ""), alternate(judged("approve", false, "")), cleanPatch, func(db storage.Store) storage.Store {
		store.Store = db.(*sqlite.Store)
		return store
	})
	store.poll = func() {
		// The status goes first, since the other call would wait for the decision.
		status, statusErr := c.HubStatus(context.Background())
		approvals, err := c.PendingApprovals(context.Background())
		polled <- answer{approvals, status.Full, errors.Join(statusErr, err)}
	}
	// The second task is queued behind the gate of the first one.
	if err := c.Pause(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	first, second := c.SubmitTask(t, "repo"), c.SubmitTask(t, "repo")
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, task := range []tasks.Task{first, second} {
		hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
		got := <-polled
		if got.err != nil || len(got.approvals) != 0 {
			t.Fatalf("pending approvals during the automatic decision = %+v, %v, want none", got.approvals, got.err)
		}
		for _, project := range got.full {
			if len(project.AwaitingApproval) != 0 {
				t.Fatalf("full project during the automatic decision = %+v, want none awaiting approval", project)
			}
		}
	}
}

func TestRiskGateAsksAPerson(t *testing.T) {
	// A confined run whose approval names no judge.
	undeclared := strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
		`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1)
	for _, tt := range []struct {
		name, config, diff string
		script             hubtest.InvocationScript
		wantWhy            []string
	}{
		{"rails require a person", judgeConfig("", `"rails":{"paths":{"require_approval":["internal/storage/**"]}},`),
			hubtest.PatchOf("internal/storage/db.go", "x"), alternate(judged("approve", false, "")),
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
			c := hubtest.StartContinueHubOn(t, tt.config, tt.script, tt.diff, func(db storage.Store) storage.Store { return db })
			task := c.SubmitTask(t, "repo")
			hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
			item := hubtest.SoleApproval(t, c.Db)
			report := approvalRisk(t, item)
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
			if auto := gateEvents(t, c.Db, task.ID, tasks.ApprovalAuto); len(auto) != 0 {
				t.Fatalf("approval_auto = %+v, want none", auto)
			}
		})
	}
}

// humanApproval waits for the task's pending approval that follows the
// given number of revisions.
func humanApproval(t *testing.T, db storage.Reader, id string, revisions int) tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(hubtest.Wait)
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
	secret := hubtest.PatchOf("internal/app/app.go", `key := "AKIAABCDEFGHIJKLMNOP"`)
	c := hubtest.StartContinueHubOn(t, judgeConfig(`,"policy":"never","max_revisions":1`, ""), alternate(judged("approve", false, "")), secret,
		func(db storage.Store) storage.Store { return db })
	task := c.SubmitTask(t, "repo")
	// The first approval went back to the work; the second waits for a person.
	item := humanApproval(t, c.Db, task.ID, 1)
	calls := c.Agent.Steps()
	if len(calls) != 4 || !strings.Contains(calls[2].Prompt, "The hub's rails block this change") || strings.Contains(calls[2].Prompt, "AKIA") {
		t.Fatalf("invocations = %d, revised prompt = %q", len(calls), calls[min(2, len(calls)-1)].Prompt)
	}
	const railed = "What the rules blocked (JSON list, oldest first):\n[\"The hub's rails block this change"
	for i, call := range calls {
		if got := strings.Contains(call.Prompt, railed); got != (i == 3) {
			t.Errorf("invocation %d says what the rules blocked = %t", i, got)
		}
	}
	report := approvalRisk(t, item)
	if !report.Blocked() || report.Outcome != workflows.GateHuman ||
		!slices.Equal(report.Why, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("risk = %+v", report)
	}
	auto := gateEvents(t, c.Db, task.ID, tasks.ApprovalAuto)
	if len(auto) != 1 || auto[0].Outcome != workflows.GateRequestChanges || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 1 {
		t.Fatalf("approval_auto = %+v, want only the automatic revision", auto)
	}

	ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator})
	_, err := c.Decide(ctx, item.ID, item.Hash, tasks.Approve, "  ")
	var hubErr *fault.Error
	if !errors.As(err, &hubErr) || hubErr.Kind != fault.ReasonRequired {
		t.Fatalf("approve without a reason = %v, want %v", err, fault.ReasonRequired)
	}
	if forced := gateEvents(t, c.Db, task.ID, tasks.ApprovalForced); len(forced) != 0 {
		t.Fatalf("approval_forced before the decision = %+v", forced)
	}
	if _, err := c.Decide(ctx, item.ID, item.Hash, tasks.Approve, "test fixture key"); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
	forced := gateEvents(t, c.Db, task.ID, tasks.ApprovalForced)
	if len(forced) != 1 || forced[0].ApprovalID != item.ID || forced[0].Reason != "test fixture key" || forced[0].Actor.Kind != tasks.ActorOperator ||
		!slices.Equal(forced[0].Facts, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("approval_forced = %+v", forced)
	}
}

// Without the denied paths nothing of the work is left, so the gate does not
// send it back.
func TestRiskGateAsksAPersonWhenTheWholeChangeIsDenied(t *testing.T) {
	workflow := hubtest.PatchOf(".github/workflows/ci.yml", "on: push")
	for _, tt := range []struct {
		name, diff    string
		wantRevisions int
	}{
		{"whole change", workflow, 0},
		{"part of the change", workflow + cleanPatch, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := hubtest.StartContinueHubOn(t, judgeConfig(`,"max_revisions":1`, ""), alternate(judged("approve", false, "")), tt.diff,
				func(db storage.Store) storage.Store { return db })
			item := humanApproval(t, c.Db, c.SubmitTask(t, "repo").ID, tt.wantRevisions)
			if report := approvalRisk(t, item); !report.Blocked() || report.Outcome != workflows.GateHuman {
				t.Fatalf("risk = %+v, want a person to decide on the block", report)
			}
		})
	}
}

func TestFailureNamesTheRailsThatLeftNothing(t *testing.T) {
	var c *hubtest.ContinueHub
	ready := make(chan struct{})
	c = hubtest.StartContinueHubOn(t, judgeConfig("", ""), func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 2 {
			<-ready
			ws := c.Deliverer.Workspaces.(*hubtest.AcceptanceWorkspace)
			ws.Mu.Lock()
			ws.Diff = nil
			ws.Mu.Unlock()
		}
		return alternate(judged("approve", false, ""))("", n, agents.Step{})
	}, hubtest.PatchOf("app.go", `key := "AKIAABCDEFGHIJKLMNOP"`), func(db storage.Store) storage.Store { return db })
	close(ready)
	failed := hubtest.WaitForStatus(t, c.Db, c.SubmitTask(t, "repo").ID, tasks.Failed)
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
			c := hubtest.StartContinueHubOn(t, config, script, hubtest.PatchOf("internal/storage/db.go", "x"), func(db storage.Store) storage.Store { return db })
			task := c.SubmitTask(t, "repo")
			hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Running)
			active, err := c.Db.Active(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// Narrowing rails needs no confirmation and keeps the running task.
			if _, err := c.Publish(t.Context(), []byte(judgeConfig(`,"max_revisions":1`, tt.rails)), active.ID, false); err != nil {
				t.Fatal(err)
			}
			close(release)
			report := approvalRisk(t, humanApproval(t, c.Db, task.ID, tt.wantRevisions))
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
		})
	}
}

func TestBudgetPausesARunningStepUntilTheNextDay(t *testing.T) {
	config := strings.Replace(judgeConfig("", ""), `"approvals":{"timeout":"1h"}`, `"rails":{"budgets":{"tokens_per_day":1}}`, 1)
	c := hubtest.StartContinueHubOn(t, config, alternate(judged("approve", false, "")), cleanPatch,
		func(db storage.Store) storage.Store { return db })
	task := c.SubmitTask(t, "repo")

	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	midnight := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	if paused.Reason != tasks.PauseBudget || !paused.ResumeAt.Equal(midnight) || len(c.Agent.Steps()) != 1 {
		t.Fatalf("paused task = %+v after %d invocations", paused, len(c.Agent.Steps()))
	}
	events, err := c.Db.Events(t.Context(), task.ID, tasks.BudgetExhausted)
	if err != nil || len(events) != 1 {
		t.Fatalf("budget_exhausted = %+v, %v", events, err)
	}
	var data struct {
		Scope, Level string
		Limit, Used  int
	}
	if err := json.Unmarshal(events[0].Data, &data); err != nil || data.Scope != workflows.BudgetTokensPerDay ||
		data.Level != workflows.BudgetLevelAll || data.Limit != 1 || data.Used != 2 {
		t.Fatalf("budget_exhausted = %s, %v", events[0].Data, err)
	}
	quotas, err := c.Db.ActiveProviderQuotas(t.Context(), c.Clock.Now())
	if err != nil || len(quotas) != 0 {
		t.Fatalf("a spent budget reads as provider quota: %+v, %v", quotas, err)
	}

	c.Clock.Advance(14*time.Hour + time.Second)
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
	if len(c.Agent.Steps()) != 2 {
		t.Fatalf("invocations = %d, want implement and review once each", len(c.Agent.Steps()))
	}
}

func TestBudgetHoldsNewTasksInTheirScope(t *testing.T) {
	const config = `{
	"apiVersion":"goworker/v1",%s
	"projects":{"repo":{"root":"/repo"%s},"other":{"root":"/other"%s}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo","other"],%s"steps":[
		{"id":"implement","type":"agent","profile":"agent"},
		{"id":"gate","type":"approval","of":["implement"],"policy":"always"}
	]}}
}`
	rails := func(budget string) string { return `,"rails":{"budgets":` + budget + `}` }
	for _, tt := range []struct {
		name, top, repo, other, workflow, scope string
	}{
		{name: "tasks of all", top: `"rails":{"budgets":{"tasks_per_day":1}},`, scope: "all"},
		{name: "tokens of all", top: `"rails":{"budgets":{"tokens_per_day":1}},`, scope: "all"},
		{name: "tasks of the workflow", workflow: `"rails":{"budgets":{"tasks_per_day":1}},`, scope: "workflow/demo"},
		{name: "tasks of another project", repo: rails(`{"tasks_per_day":1}`)},
		{name: "tokens of another project", repo: rails(`{"tokens_per_day":1}`)},
		{name: "a wider project budget keeps the total", top: `"rails":{"budgets":{"tasks_per_day":1}},`, other: rails(`{"tasks_per_day":9}`), scope: "all"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := hubtest.StartContinueHubOn(t, fmt.Sprintf(config, tt.top, tt.repo, tt.other, tt.workflow),
				func(string, int, agents.Step) (fake.Config, error) { return hubtest.Implemented(), nil }, cleanPatch,
				func(db storage.Store) storage.Store { return db })
			first := c.SubmitTask(t, "repo")
			hubtest.WaitForStatus(t, c.Db, first.ID, tasks.AwaitingApproval)
			second := c.SubmitTask(t, "other")
			if tt.scope == "" {
				hubtest.WaitForStatus(t, c.Db, second.ID, tasks.AwaitingApproval)
				return
			}
			time.Sleep(1500 * time.Millisecond)
			if held, err := c.Db.Get(t.Context(), second.ID); err != nil || held.Status != tasks.Queued {
				t.Fatalf("task over budget = %+v, %v, want queued", held, err)
			}
			events, err := c.Db.EventsAfter(t.Context(), 0, 200, "")
			if err != nil {
				t.Fatal(err)
			}
			var noted []string
			for _, event := range events {
				if event.Kind == tasks.BudgetExhausted && event.TaskID == nil {
					noted = append(noted, string(event.Data))
				}
			}
			if len(noted) != 1 || !strings.Contains(noted[0], `"level":"`+tt.scope+`"`) {
				t.Fatalf("budget_exhausted = %q, want one for %s", noted, tt.scope)
			}
			c.Clock.Advance(14*time.Hour + time.Second)
			hubtest.WaitForStatus(t, c.Db, second.ID, tasks.AwaitingApproval)
		})
	}
}

func TestAdmissionRefusesDeniedTouches(t *testing.T) {
	config := func(access, about string) string {
		return `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"agent":{"adapter":"fake","access":"` + access + `"}},
	"workflows":{"demo":{"projects":["repo"],"inputs":{"files":{"type":"string","max_bytes":200}},"steps":[
		{"id":"implement","type":"agent","profile":"agent","context":` + about + `},
		{"id":"gate","type":"approval","of":["implement"]}
	]}}
}`
	}
	for _, tt := range []struct {
		name, access, context, inputs string
		wantBlocked                   bool
	}{
		{name: "static touch of a denied directory", access: "edit", context: `{"touches":[".github/workflows/"]}`, wantBlocked: true},
		{name: "denied file from the inputs", access: "edit", context: `{"touches_input":"files"}`, inputs: `{"files":"docs/a.md\nconfig/.env"}`, wantBlocked: true},
		{name: "allowed paths", access: "edit", context: `{"touches_input":"files"}`, inputs: `{"files":"docs/a.md"}`},
		{name: "a wider directory is left to the gate", access: "edit", context: `{"touches":[".github/"]}`},
		{name: "a reader may look", access: "read_only", context: `{"touches":[".env"]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters()})
			hubtest.PublishConfig(t, h, config(tt.access, tt.context))
			_, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(tt.inputs)})
			var failure *fault.Error
			if blocked := errors.As(err, &failure) && failure.Kind == fault.RailBlocked; blocked != tt.wantBlocked || (!blocked && err != nil) {
				t.Fatalf("submit error = %v, want blocked %v", err, tt.wantBlocked)
			}
			list, err := db.List(t.Context())
			if err != nil || (len(list) == 0) != tt.wantBlocked {
				t.Fatalf("tasks = %+v, %v", list, err)
			}
		})
	}
}

func TestAdmissionRefusalIsAuditedForTriggersAndAgents(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters()})
	if _, err := h.Publish(ctx, []byte(`{
	"apiVersion":"goworker/v1",
	"triggers":{"intake":{"source":"fire","project":"repo","sample":{"file":"a"},"target":{"workflow":"demo","inputs":{"files":"{{.data.file}}"}}}},
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"agent":{"adapter":"fake","access":"edit"}},
	"workflows":{"demo":{"projects":["repo"],"inputs":{"files":{"type":"string","max_bytes":200}},"steps":[
		{"id":"implement","type":"agent","profile":"agent","context":{"touches_input":"files"}},
		{"id":"gate","type":"approval","of":["implement"]}
	]}}
}`), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		submit func() error
		events func() ([]tasks.Event, error)
	}{
		{"trigger", func() error {
			_, _, err := h.FireTrigger(ctx, "intake", "r1", json.RawMessage(`{"file":".env"}`))
			return err
		}, func() ([]tasks.Event, error) { return db.TriggerEvents(ctx, "intake", 10) }},
		{"agent", func() error {
			_, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo", Source: "agent", ParentTaskID: parent.ID,
				Inputs: json.RawMessage(`{"files":".env"}`)})
			return err
		}, func() ([]tasks.Event, error) { return db.Events(ctx, parent.ID, tasks.RailBlockedAdmission) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var failure *fault.Error
			if err := tt.submit(); !errors.As(err, &failure) || failure.Kind != fault.RailBlocked {
				t.Fatalf("submit error = %v", err)
			}
			events, err := tt.events()
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(events, func(e tasks.Event) bool { return e.Kind == tasks.RailBlockedAdmission })
			var data struct {
				Reason, Detail string
				Facts          []string
			}
			if i < 0 || json.Unmarshal(events[i].Data, &data) != nil || data.Reason != intake.ReasonPathsDeny || data.Detail == "" ||
				!slices.Equal(data.Facts, []string{"block paths.deny: .env matches .env*"}) {
				t.Fatalf("events = %+v", events)
			}
		})
	}
}

func TestAutonomyPauseLeavesApprovalsToAPerson(t *testing.T) {
	c := hubtest.StartContinueHubOn(t, judgeConfig("", ""), alternate(judged("approve", false, "")), cleanPatch,
		func(db storage.Store) storage.Store { return db })
	if err := c.PauseAutonomy(t.Context(), "incident"); err != nil {
		t.Fatal(err)
	}
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, c.Db)
	if risk := approvalRisk(t, item); !slices.Equal(risk.Why, []string{"autonomy is paused"}) || !slices.Equal(risk.Codes, []string{workflows.CodeAutonomyPaused}) {
		t.Fatalf("risk = %+v", risk)
	}
	status, err := c.Status(t.Context())
	if err != nil || status.AutonomyPaused == nil || *status.AutonomyPaused != (storage.Autonomy{By: "operator", Why: "incident"}) {
		t.Fatalf("status = %+v, %v", status, err)
	}

	if err := c.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	// What was left pending stays with the person, who can still decide it.
	if auto := gateEvents(t, c.Db, task.ID, tasks.ApprovalAuto); len(auto) != 0 {
		t.Fatalf("approval_auto = %+v", auto)
	}
	if _, err := c.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
	next := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, next.ID, tasks.Succeeded)
}

func TestAutonomyEventsSayWho(t *testing.T) {
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db})
	if err := h.PauseAutonomy(t.Context(), "incident"); err != nil {
		t.Fatal(err)
	}
	if err := h.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	events, err := db.EventsAfter(t.Context(), 0, 10, "")
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	for i, want := range []struct {
		kind tasks.EventKind
		data string
	}{
		{tasks.AutonomyPaused, `{"by":"operator","why":"incident"}`},
		{tasks.AutonomyResumed, `{"by":"operator"}`},
	} {
		if events[i].Kind != want.kind || string(events[i].Data) != want.data {
			t.Errorf("event %d = %s %s", i, events[i].Kind, events[i].Data)
		}
	}
}

func TestAutonomyPauseHoldsCoordinatorWakes(t *testing.T) {
	var first tasks.Task
	rig := hubtest.NewCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first = submit("A")
			submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" },
	)
	coordinator := rig.Submit(t)
	rig.Turn(t)
	hubtest.WaitForStatus(t, rig.Db, coordinator.ID, tasks.Waiting)
	if err := rig.Hub.PauseAutonomy(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	// A new goal would spend its turn without launching anything.
	if _, _, err := rig.Hub.Submit(t.Context(), storage.Request{Workflow: coordinator.Workflow, Project: coordinator.Project, Inputs: coordinator.Inputs}); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("submit of a goal = %v", err)
	}
	rig.ApproveChild(t, first.ID) // a person still decides
	rig.Clock.Advance(2*time.Minute + time.Second)
	select {
	case <-rig.Coord.Prompts:
		t.Fatal("a coordinator woke while autonomy was paused")
	case <-time.After(1500 * time.Millisecond):
	}
	if err := rig.Db.Wake(t.Context(), coordinator.ID, 1, 3); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("wake = %v", err)
	}
	if err := rig.Hub.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.Turn(t)
}

func TestAutonomyPauseHoldsTriggersWithoutLoss(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hubtest.NewTriggerHub(t, db, &now, hubtest.MinuteTrigger)
	before, err := db.TriggerState(ctx, "intake")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PauseAutonomy(ctx, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	hubtest.PollTimes(t, h, 3)
	after, err := db.TriggerState(ctx, "intake")
	if err != nil || after.Cursor != before.Cursor || len(hubtest.TaskInputs(t, db)) != 0 {
		t.Fatalf("paused state = %+v, %v, want cursor %q and no tasks", after, err, before.Cursor)
	}
	if err := h.ResumeAutonomy(ctx); err != nil {
		t.Fatal(err)
	}
	hubtest.PollTimes(t, h, 3)
	if got := hubtest.TaskInputs(t, db); len(got) != 2 {
		t.Fatalf("tasks after resume = %q, want both slots", got)
	}
}

func TestAutonomyPauseRefusesAManualFire(t *testing.T) {
	db := hubtest.OpenStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hubtest.NewTriggerHub(t, db, &now, hubtest.ManualTrigger)
	if err := h.PauseAutonomy(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	data := json.RawMessage(`{"title":"later"}`)
	if _, _, err := h.FireTrigger(t.Context(), "intake", "r1", data); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("fire = %v", err)
	}
	if err := h.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, duplicate, err := h.FireTrigger(t.Context(), "intake", "r1", data); err != nil || duplicate {
		t.Fatalf("fire after resume = %v, %v", duplicate, err)
	}
}
