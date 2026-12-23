package hub

import (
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
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestBudgetPausesARunningStepUntilTheNextDay(t *testing.T) {
	config := strings.Replace(judgeConfig("", ""), `"approvals":{"timeout":"1h"}`, `"rails":{"budgets":{"tokens_per_day":1}}`, 1)
	c := startContinueHubOn(t, config, alternate(judged("approve", false, "")), cleanPatch,
		func(db storage.Store) storage.Store { return db })
	task := c.submit(t, "repo")

	paused := waitForStatus(t, c.db, task.ID, tasks.Paused)
	midnight := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	if paused.Reason != tasks.PauseBudget || !paused.ResumeAt.Equal(midnight) || len(c.agent.steps()) != 1 {
		t.Fatalf("paused task = %+v after %d invocations", paused, len(c.agent.steps()))
	}
	events, err := c.db.Events(t.Context(), task.ID, tasks.BudgetExhausted)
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
	quotas, err := c.db.ActiveProviderQuotas(t.Context(), c.clock.Now())
	if err != nil || len(quotas) != 0 {
		t.Fatalf("a spent budget reads as provider quota: %+v, %v", quotas, err)
	}

	c.clock.Advance(14*time.Hour + time.Second)
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	if len(c.agent.steps()) != 2 {
		t.Fatalf("invocations = %d, want implement and review once each", len(c.agent.steps()))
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
			c := startContinueHubOn(t, fmt.Sprintf(config, tt.top, tt.repo, tt.other, tt.workflow),
				func(string, int, agents.Step) (fake.Config, error) { return implemented(), nil }, cleanPatch,
				func(db storage.Store) storage.Store { return db })
			first := c.submit(t, "repo")
			waitForStatus(t, c.db, first.ID, tasks.AwaitingApproval)
			second := c.submit(t, "other")
			if tt.scope == "" {
				waitForStatus(t, c.db, second.ID, tasks.AwaitingApproval)
				return
			}
			time.Sleep(1500 * time.Millisecond)
			if held, err := c.db.Get(t.Context(), second.ID); err != nil || held.Status != tasks.Queued {
				t.Fatalf("task over budget = %+v, %v, want queued", held, err)
			}
			events, err := c.db.EventsAfter(t.Context(), 0, 200, "")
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
			c.clock.Advance(14*time.Hour + time.Second)
			waitForStatus(t, c.db, second.ID, tasks.AwaitingApproval)
		})
	}
}

func TestAdmissionRefusesDeniedTouches(t *testing.T) {
	config := func(access, context string) string {
		return `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"agent":{"adapter":"fake","access":"` + access + `"}},
	"workflows":{"demo":{"projects":["repo"],"inputs":{"files":{"type":"string","max_bytes":200}},"steps":[
		{"id":"implement","type":"agent","profile":"agent","context":` + context + `},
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
			db := openTestStore(t)
			h := New(Deps{Store: db, Specs: testAdapters()})
			publishConfig(t, h, config(tt.access, tt.context))
			_, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(tt.inputs)})
			var failure *Error
			if blocked := errors.As(err, &failure) && failure.Kind == RailBlocked; blocked != tt.wantBlocked || (!blocked && err != nil) {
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
	db := openTestStore(t)
	h := New(Deps{Store: db, Specs: testAdapters()})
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
			var failure *Error
			if err := tt.submit(); !errors.As(err, &failure) || failure.Kind != RailBlocked {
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
			if i < 0 || json.Unmarshal(events[i].Data, &data) != nil || data.Reason != reasonPathsDeny || data.Detail == "" ||
				!slices.Equal(data.Facts, []string{"block paths.deny: .env matches .env*"}) {
				t.Fatalf("events = %+v", events)
			}
		})
	}
}

func TestAutonomyPauseLeavesApprovalsToAPerson(t *testing.T) {
	c := startContinueHubOn(t, judgeConfig("", ""), alternate(judged("approve", false, "")), cleanPatch,
		func(db storage.Store) storage.Store { return db })
	if err := c.PauseAutonomy(t.Context(), "incident"); err != nil {
		t.Fatal(err)
	}
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, c.db)
	if risk := approvalRisk(t, approval); !slices.Equal(risk.Why, []string{"autonomy is paused"}) || !slices.Equal(risk.Codes, []string{workflows.CodeAutonomyPaused}) {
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
	if auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto); len(auto) != 0 {
		t.Fatalf("approval_auto = %+v", auto)
	}
	if _, err := c.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	next := c.submit(t, "repo")
	waitForStatus(t, c.db, next.ID, tasks.Succeeded)
}

func TestAutonomyEventsSayWho(t *testing.T) {
	db := openTestStore(t)
	h := New(Deps{Store: db})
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
	rig := newCoordinatorRig(t, `{"batch":"2m","max_wakes":3}`,
		func(_ *testing.T, _ string, submit func(string) tasks.Task) (string, string) {
			first = submit("A")
			submit("B")
			return "wait", ""
		},
		func(*testing.T, string, func(string) tasks.Task) (string, string) { return "wait", "" },
	)
	coordinator := rig.submit(t)
	rig.turn(t)
	waitForStatus(t, rig.db, coordinator.ID, tasks.Waiting)
	if err := rig.hub.PauseAutonomy(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	rig.approveChild(t, first.ID) // a person still decides
	rig.clock.Advance(2*time.Minute + time.Second)
	select {
	case <-rig.coord.prompts:
		t.Fatal("a coordinator woke while autonomy was paused")
	case <-time.After(1500 * time.Millisecond):
	}
	if err := rig.db.Wake(t.Context(), coordinator.ID, 1, 3); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("wake = %v", err)
	}
	if err := rig.hub.ResumeAutonomy(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.turn(t)
}

func TestAutonomyPauseHoldsTriggersWithoutLoss(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, minuteTrigger)
	before, err := db.TriggerState(ctx, "intake")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PauseAutonomy(ctx, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	pollTimes(t, h, 3)
	after, err := db.TriggerState(ctx, "intake")
	if err != nil || after.Cursor != before.Cursor || len(taskInputs(t, db)) != 0 {
		t.Fatalf("paused state = %+v, %v, want cursor %q and no tasks", after, err, before.Cursor)
	}
	if err := h.ResumeAutonomy(ctx); err != nil {
		t.Fatal(err)
	}
	pollTimes(t, h, 3)
	if got := taskInputs(t, db); len(got) != 2 {
		t.Fatalf("tasks after resume = %q, want both slots", got)
	}
}

func TestAutonomyPauseRefusesAManualFire(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, manualTrigger)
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
