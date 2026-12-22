package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func ptr(n int64) *int64 { return &n }

func recordEvents(t *testing.T, db storage.Store, task tasks.Task, events ...tasks.Event) {
	t.Helper()
	if err := db.RecordAgentEvents(t.Context(), task.ID, task.AttemptID, events); err != nil {
		t.Fatal(err)
	}
}

func event(kind tasks.EventKind, step int, data string) tasks.Event {
	return tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}
}

// reportFixture runs a coordinator task with one revision and one child through the store.
func reportFixture(t *testing.T) (*Hub, tasks.Task, tasks.Task) {
	t.Helper()
	ctx := t.Context()
	db := openTestStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "coordinate", Project: "alpha", Signature: testSignature,
		Inputs: json.RawMessage(`{"summary":"Ship the report","board_id":"T-1","brief":"Split the work"}`)})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil || claimed.ID != parent.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	longReport := strings.Repeat("é", client.MaxReportExcerptBytes)
	recordEvents(t, db, claimed,
		event(tasks.MemberAssigned, 0, `{"member":"alice","profile":"coder","provider":"fake","waited_ms":250}`),
		event(tasks.CheckFailed, 1, `{"step":"check","exit_code":1,"scope_result":"in_scope","failures":[{"package":"p/x","tests":["TestA"]}]}`),
		event(tasks.FixAttemptStarted, 0, `{"step":"implement","attempt":1}`),
		event(tasks.FixAttemptCompleted, 0, `{"step":"implement","output":"fixed the helper"}`),
		event(tasks.CheckPassed, 1, `{"step":"check"}`),
		event(tasks.AgentNote, 0, `{"text":"out_of_scope: flaky test in y"}`),
		event(tasks.AgentNote, 0, `{"text":"just a note"}`),
	)
	step := func(row storage.StepUsage, evidence string) {
		t.Helper()
		if err := db.Advance(ctx, claimed.ID, claimed.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(evidence)}, row); err != nil {
			t.Fatal(err)
		}
	}
	implement := storage.StepUsage{Step: 0, StepID: "implement", Member: "alice", Profile: "coder", Provider: "fake",
		Duration: 2 * time.Second, TokensIn: ptr(100), TokensOut: ptr(20), Cached: ptr(40)}
	review := storage.StepUsage{Step: 1, StepID: "review", Member: "reviewer", Profile: "reviewer", Provider: "fake", Duration: time.Second}
	step(implement, `{"step":"implement","output":"{\"status\":\"done\",\"out_of_scope\":[\"docs are stale\"]}","handoff":true}`)
	step(review, `{"step":"review","output":"`+longReport+`"}`)
	gate := func(hash string) {
		t.Helper()
		err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`),
			Expires: time.Now().Add(time.Hour), MaxRevisions: 1})
		if err != nil {
			t.Fatal(err)
		}
	}
	first := testHash("first")
	gate(first)
	if _, err := db.RequestChanges(ctx, soleApproval(t, db).ID, first, "rename the helper", 0); err != nil {
		t.Fatal(err)
	}
	child, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "implement", Project: "beta", Signature: testSignature[:63] + "1",
		Source: "agent/" + parent.ID, ParentTaskID: parent.ID, FollowUpLimit: 3,
		Inputs: json.RawMessage(`{"brief":"Build the table","touches":"internal/cli/\ninternal/hub/"}`)})
	if err != nil {
		t.Fatal(err)
	}
	// The revised parent has priority over the queued child.
	if claimed, err = db.Claim(ctx); err != nil || claimed.ID != parent.ID {
		t.Fatalf("reclaim = %+v, %v", claimed, err)
	}
	step(storage.StepUsage{Step: 0, StepID: "implement", Member: "alice", Profile: "coder", Provider: "fake", Duration: 3 * time.Second, TokensIn: ptr(50), TokensOut: ptr(5)}, `{"step":"implement"}`)
	step(review, `{"step":"review"}`)
	second := testHash("second")
	gate(second)
	if _, err := db.Decide(ctx, soleApproval(t, db).ID, second, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	if claimed, err = db.Claim(ctx); err != nil || claimed.ID != parent.ID {
		t.Fatalf("final claim = %+v, %v", claimed, err)
	}
	if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "goworker/t_0001", Commit: strings.Repeat("a", 40)}); err != nil {
		t.Fatal(err)
	}
	childTask, err := db.Claim(ctx)
	if err != nil || childTask.ID != child.ID {
		t.Fatalf("child claim = %+v, %v", childTask, err)
	}
	recordEvents(t, db, childTask, event(tasks.MemberAssigned, 0, `{"member":"bob","profile":"coder","provider":"fake","waited_ms":10}`))
	if err := db.Finish(ctx, childTask.ID, childTask.AttemptID, tasks.Failed, "boom", tasks.Delivery{},
		storage.StepUsage{Step: 0, StepID: "implement", Member: "bob", Profile: "coder", Provider: "fake", Duration: time.Second, TokensIn: ptr(7), TokensOut: ptr(3), Cached: ptr(2)}); err != nil {
		t.Fatal(err)
	}
	return New(Deps{Store: db}), parent, child
}

func TestReportCoversATaskTreeWithARevision(t *testing.T) {
	h, parent, child := reportFixture(t)
	report, err := h.Report(t.Context(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task := report.Task; task.ID != parent.ID || task.Summary != "Ship the report" || task.BoardID != "T-1" || task.Status != client.TaskSucceeded ||
		task.Branch != "goworker/t_0001" || task.Commit != strings.Repeat("a", 40) || report.Brief != "Split the work" {
		t.Fatalf("task = %+v brief %q", task, report.Brief)
	}
	if len(report.Choices) != 1 || report.Choices[0] != (client.ReportChoice{ID: child.ID, Workflow: "implement", Brief: "Build the table", Touches: "internal/cli/\ninternal/hub/"}) {
		t.Fatalf("choices = %+v", report.Choices)
	}
	if len(report.Steps) != 4 || report.Steps[0].Member != "alice" || report.Steps[0].WaitedMS != 250 || report.Steps[0].TokensCached == nil || *report.Steps[0].TokensCached != 40 ||
		report.Steps[1].TokensIn != nil || report.Steps[2].WaitedMS != 0 || report.Steps[1].Member != "reviewer" || report.Steps[1].WaitedMS != 0 {
		t.Fatalf("steps = %+v", report.Steps)
	}
	if len(report.Checks) != 2 || !report.Checks[0].Repaired || report.Checks[0].Result != "failed" || report.Checks[0].ScopeResult != "in_scope" ||
		report.Checks[0].Failures[0].Package != "p/x" || report.Checks[1].Result != "passed" {
		t.Fatalf("checks = %+v", report.Checks)
	}
	if len(report.Repairs) != 1 || report.Repairs[0].State != "completed" || report.Repairs[0].Excerpt != "fixed the helper" || report.Repairs[0].ScopeResult != "in_scope" {
		t.Fatalf("repairs = %+v", report.Repairs)
	}
	if len(report.Handoffs) != 2 || report.Handoffs[0].Kind != "handoff" || report.Handoffs[0].Truncated ||
		report.Handoffs[1].Kind != "report" || !report.Handoffs[1].Truncated || len(report.Handoffs[1].Excerpt) > client.MaxReportExcerptBytes {
		t.Fatalf("handoffs = %+v", report.Handoffs)
	}
	if len(report.OutOfScope) != 2 || report.OutOfScope[0].Source != "handoff" && report.OutOfScope[1].Source != "handoff" {
		t.Fatalf("out of scope = %+v", report.OutOfScope)
	}
	if len(report.Approvals) != 2 || report.Approvals[0].State != client.ApprovalChangesRequested || report.Approvals[0].Feedback != "rename the helper" ||
		report.Approvals[1].State != client.ApprovalApproved || report.Approvals[1].Revisions != 1 {
		t.Fatalf("approvals = %+v", report.Approvals)
	}
	if got := report.Totals; got.Tasks != 1 || got.Steps != 4 || got.Revisions != 1 || got.Repairs != 1 || got.FailedChecks != 1 || got.WaitedMS != 250 ||
		got.TokensIn == nil || *got.TokensIn != 150 || *got.TokensOut != 25 || *got.TokensCached != 40 {
		t.Fatalf("totals = %+v", got)
	}
	if len(report.Children) != 1 || report.Children[0].Task.ParentID != parent.ID || report.Children[0].Task.Status != client.TaskFailed {
		t.Fatalf("children = %+v", report.Children)
	}
	if got := report.TreeTotals; got.Tasks != 2 || got.Steps != 5 || got.WaitedMS != 260 || *got.TokensIn != 157 || *got.TokensOut != 28 || *got.TokensCached != 42 {
		t.Fatalf("tree totals = %+v", got)
	}
	if _, err := h.Report(t.Context(), "t_9999"); err == nil {
		t.Fatal("unknown task must fail")
	}
}

func TestReportJSONShapeGolden(t *testing.T) {
	h, parent, _ := reportFixture(t)
	report, err := h.Report(t.Context(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "report.golden.json")
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != string(got) {
		t.Fatalf("report JSON differs from %s (run go test -run Golden -update): %v\n%s", path, err, got)
	}
}

const reportRunConfig = `{
	"apiVersion":"goworker/v1",
	"max_slots":5,
	"projects":{"repo":{"root":"/repo","max_parallel":5,"check":{"argv":["fake-check"]}}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["route"]}],
	"profiles":{"coord":{"adapter":"fake","tools":["task.submit"]},"ada":{"adapter":"fake","model":"ada","access":"edit"}},
	"team":{
		"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
		"ada":{"profile":"ada","role":"implementer","description":"Implements."}
	},
	"workflows":{"route":{"projects":["repo"],"inputs":{"brief":{"type":"string","max_bytes":256},"touches":{"type":"string","max_bytes":256}},"steps":[
		{"id":"implement","type":"agent","role":"implementer","check":true,"max_fix_attempts":1},
		{"id":"gate","type":"approval","of":["implement"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`

// approvalOf returns the pending approval of one task.
func approvalOf(t *testing.T, db storage.Reader, id string, pending int) tasks.Approval {
	t.Helper()
	for _, item := range waitForApprovals(t, db, pending) {
		if item.TaskID == id {
			return item
		}
	}
	t.Fatalf("task %s has no pending approval", id)
	return tasks.Approval{}
}

// A real run: a failed check, a repair on the held member, a child that keeps
// the only member busy while the parent's revision waits, and a rejected child.
func TestReportOfAFakeRunWithAChildAndARevision(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	agentsFor := newMemberAgents(true)
	agentsFor.failChecks.Store(1)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	if _, err := h.Publish(ctx, []byte(reportRunConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	parent := submitRoute(t, h)
	for range 2 { // the first run, then its repair
		receiveCall(t, agentsFor)
		agentsFor.release <- struct{}{}
	}
	first := approvalOf(t, db, parent.ID, 1)
	child, _, err := h.Submit(ctx, storage.Request{Workflow: "route", Project: "repo", Source: "agent", ParentTaskID: parent.ID, FollowUpLimit: 3,
		Inputs: json.RawMessage(`{"brief":"Build the table","touches":"internal/cli/\ninternal/hub/"}`)})
	if err != nil {
		t.Fatal(err)
	}
	receiveCall(t, agentsFor) // the child holds the only member
	if _, err := h.RequestChanges(ctx, first.ID, first.Hash, "rename the helper\nand its tests"); err != nil {
		t.Fatal(err)
	}
	waitForMemberQueue(t, h, []string{parent.ID})
	time.Sleep(30 * time.Millisecond)
	agentsFor.release <- struct{}{} // the child finishes, the revision gets the member
	receiveCall(t, agentsFor)
	agentsFor.release <- struct{}{}
	waitForApprovals(t, db, 2)
	childApproval := approvalOf(t, db, child.ID, 2)
	if _, err := h.Decide(ctx, childApproval.ID, childApproval.Hash, tasks.Reject, "too broad"); err != nil {
		t.Fatal(err)
	}
	second := approvalOf(t, db, parent.ID, 1)
	if _, err := h.Decide(ctx, second.ID, second.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, parent.ID, tasks.Succeeded)
	waitForStatus(t, db, child.ID, tasks.TaskRejected)

	report, err := h.Report(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	waits := assignments(t, db, parent.ID)[0]
	if len(waits) != 2 {
		t.Fatalf("assignments = %+v, want one per attempt", waits)
	}
	// Initial run, its repair on the same lease, then the revision that waited.
	if len(report.Steps) != 3 || waits[1].WaitedMS < 25 {
		t.Fatalf("steps = %+v, waits = %+v", report.Steps, waits)
	}
	for i, want := range []int64{waits[0].WaitedMS, 0, waits[1].WaitedMS} {
		if got := report.Steps[i]; got.Member != "ada" || got.Profile != "ada" || got.WaitedMS != want {
			t.Errorf("step %d = %+v, want member ada waiting %dms", i, got, want)
		}
	}
	if len(report.Checks) != 3 || report.Checks[0].Result != "failed" || !report.Checks[0].Repaired ||
		report.Checks[1].Result != "passed" || report.Checks[2].Result != "passed" {
		t.Fatalf("checks = %+v", report.Checks)
	}
	if len(report.Repairs) != 1 || report.Repairs[0].State != "completed" || report.Repairs[0].Attempt != 1 || !strings.Contains(report.Repairs[0].Excerpt, "ada done") {
		t.Fatalf("repairs = %+v", report.Repairs)
	}
	if len(report.Approvals) != 2 || report.Approvals[0].State != client.ApprovalChangesRequested || report.Approvals[0].Feedback != "rename the helper\nand its tests" ||
		report.Approvals[1].State != client.ApprovalApproved || report.Approvals[1].Revisions != 1 {
		t.Fatalf("approvals = %+v", report.Approvals)
	}
	if len(report.Choices) != 1 || report.Choices[0].Touches != "internal/cli/\ninternal/hub/" || report.Choices[0].Brief != "Build the table" {
		t.Fatalf("choices = %+v", report.Choices)
	}
	if len(report.Children) != 1 {
		t.Fatalf("children = %+v", report.Children)
	}
	kid := report.Children[0]
	if kid.Task.Status != client.TaskRejected || len(kid.Approvals) != 1 || kid.Approvals[0].State != client.ApprovalRejected || kid.Approvals[0].Reason != "too broad" ||
		len(kid.Steps) != 1 || kid.Steps[0].Member != "ada" {
		t.Fatalf("child = %+v", kid)
	}
	if got := report.TreeTotals; got.Tasks != 2 || got.Steps != 4 || got.WaitedMS != report.Totals.WaitedMS+kid.Totals.WaitedMS || got.Repairs != 1 || got.Revisions != 1 {
		t.Fatalf("tree totals = %+v", got)
	}
}

func TestReportKeepsEveryDescendantInTheTotals(t *testing.T) {
	const depth = maxReportNesting + 40
	tree := make([]storage.TaskAudit, depth)
	for i := range tree {
		task := tasks.Task{ID: fmt.Sprintf("t_%04d", i+1)}
		if i > 0 {
			task.ParentID = tree[i-1].Task.ID
		}
		tree[i] = storage.TaskAudit{Task: task, Steps: []storage.StepUsage{{Step: 0, StepID: "implement", Profile: "p", Provider: "fake", Duration: time.Second}}}
	}
	report := assembleReport(tree)
	if report.TreeTotals.Tasks != depth || report.TreeTotals.Steps != depth {
		t.Fatalf("tree totals = %+v, want %d tasks", report.TreeTotals, depth)
	}
	node, nested := report, 0
	for len(node.Children) > 0 {
		node, nested = node.Children[0], nested+1
	}
	if nested != maxReportNesting || node.OmittedTasks != depth-1-maxReportNesting || node.TreeTotals.Tasks != depth-maxReportNesting {
		t.Fatalf("nested %d, omitted %d, tree %+v", nested, node.OmittedTasks, node.TreeTotals)
	}
	if raw, err := json.Marshal(report); err != nil || json.Unmarshal(raw, new(client.TaskReport)) != nil {
		t.Fatalf("a deep report must round-trip: %v", err)
	}
}

func TestReportDropsDetailToFitTheClientLimit(t *testing.T) {
	big := strings.Repeat("x", client.MaxReportExcerptBytes)
	const tasksInTree = 3000
	tree := make([]storage.TaskAudit, tasksInTree)
	for i := range tree {
		task := tasks.Task{ID: fmt.Sprintf("t_%04d", i+1)}
		if i > 0 {
			task.ParentID = tree[0].Task.ID
		}
		var events []storage.AuditEvent
		for range 4 {
			events = append(events, storage.AuditEvent{Event: tasks.Event{Kind: tasks.StepCompleted, Data: json.RawMessage(`{"step":"s","output":"` + big + `"}`)}})
		}
		tree[i] = storage.TaskAudit{Task: task, Events: events, Steps: []storage.StepUsage{{StepID: "s", Profile: "p", Provider: "fake", TokensIn: ptr(1)}}}
	}
	report := assembleReport(tree)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if report.DetailOmitted || len(report.Handoffs) != 4 || report.TreeTotals.Tasks != tasksInTree || *report.TreeTotals.TokensIn != tasksInTree {
		t.Fatalf("root kept detail %v, handoffs %d, tree %+v", !report.DetailOmitted, len(report.Handoffs), report.TreeTotals)
	}
	last := report.Children[len(report.Children)-1]
	if !last.DetailOmitted || len(last.Handoffs) != 0 || last.Totals.Steps != 1 {
		t.Fatalf("last child = %+v", last)
	}
}

func manyNotes(n int) []storage.AuditEvent {
	text := strings.Repeat("y", client.MaxReportExcerptBytes)
	events := make([]storage.AuditEvent, n)
	for i := range events {
		events[i] = storage.AuditEvent{Event: tasks.Event{Kind: tasks.AgentNote, Data: json.RawMessage(`{"text":"out_of_scope ` + text + `"}`)}}
	}
	return events
}

func TestReportKeepsAnOversizedRootUnderTheLimit(t *testing.T) {
	tree := []storage.TaskAudit{{Task: tasks.Task{ID: "t_0001"}, Events: manyNotes(3000)}}
	for i := 2; i <= 4; i++ {
		tree = append(tree, storage.TaskAudit{Task: tasks.Task{ID: fmt.Sprintf("t_%04d", i), ParentID: "t_0001", Source: "agent/t_0001"}, Events: manyNotes(1)})
	}
	report := assembleReport(tree)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if !report.DetailOmitted || report.TreeTotals.Tasks != 4 || len(report.Choices) != 3 || len(report.Children) != 3 {
		t.Fatalf("detail omitted %v, tree %+v, choices %d, children %d", report.DetailOmitted, report.TreeTotals, len(report.Choices), len(report.Children))
	}
}

func TestReportKeepsLargeChoicesUnderTheLimit(t *testing.T) {
	// One byte over the excerpt limit is clipped like any longer text.
	text := strings.Repeat("z", client.MaxReportExcerptBytes+1)
	inputs := json.RawMessage(`{"brief":"` + text + `","touches":"` + text + `"}`)
	const kids = 3000
	tree := make([]storage.TaskAudit, kids+1)
	tree[0] = storage.TaskAudit{Task: tasks.Task{ID: "t_0001"}}
	for i := 1; i <= kids; i++ {
		tree[i] = storage.TaskAudit{Task: tasks.Task{ID: fmt.Sprintf("t_%04d", i+1), ParentID: "t_0001", Source: "agent/t_0001", Inputs: inputs}}
	}
	report := assembleReport(tree)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if report.TreeTotals.Tasks != kids+1 || len(report.Choices)+report.OmittedChoices != kids {
		t.Fatalf("tree %+v, choices %d, omitted %d", report.TreeTotals, len(report.Choices), report.OmittedChoices)
	}
	if err := json.Unmarshal(raw, new(client.TaskReport)); err != nil {
		t.Fatal(err)
	}
}

func TestReportChoicesExcludeRecoveryRetries(t *testing.T) {
	tree := []storage.TaskAudit{
		{Task: tasks.Task{ID: "t_0001"}},
		{Task: tasks.Task{ID: "t_0002", ParentID: "t_0001", Source: "agent/t_0001", Workflow: "implement"}},
		{Task: tasks.Task{ID: "t_0003", ParentID: "t_0001", Source: "recovery", Workflow: "implement"}},
	}
	report := assembleReport(tree)
	if len(report.Choices) != 1 || report.Choices[0].ID != "t_0002" || len(report.Children) != 2 || report.TreeTotals.Tasks != 3 {
		t.Fatalf("choices %+v, children %d, tree %+v", report.Choices, len(report.Children), report.TreeTotals)
	}
}

func TestReportRepairsCarryTheScopeOfTheirCheck(t *testing.T) {
	ev := func(kind tasks.EventKind, step int, data string) storage.AuditEvent {
		return storage.AuditEvent{Event: tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}}
	}
	audit := storage.TaskAudit{Task: tasks.Task{ID: "t_0001"}, Events: []storage.AuditEvent{
		ev(tasks.CheckFailed, 1, `{"step":"check","exit_code":1,"scope_result":"in_scope"}`),
		ev(tasks.FixAttemptStarted, 0, `{"step":"implement","attempt":1}`),
		ev(tasks.CheckFailed, 1, `{"step":"check","exit_code":1,"scope_result":"mixed"}`),
		ev(tasks.FixAttemptStarted, 0, `{"step":"implement","attempt":2}`),
	}}
	report := assembleReport([]storage.TaskAudit{audit})
	if len(report.Repairs) != 2 || report.Repairs[0].ScopeResult != "in_scope" || report.Repairs[1].ScopeResult != "mixed" {
		t.Fatalf("repairs = %+v", report.Repairs)
	}
}
