package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// The views cover every state that a person can meet, with text from agents
// that tries to break out of its line.
func TestViews(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	ptr := func(n int64) *int64 { return &n }
	yes := true
	inputs := json.RawMessage(`{"board_id":"B-1","task":"The export fails\nwith an empty list."}`)
	task := client.Task{ID: "t_0001", Workflow: "implement", Project: "shop", Inputs: inputs, Status: client.TaskRunning, Source: "operator"}
	with := func(change func(*client.Task)) client.Task {
		changed := task
		change(&changed)
		return changed
	}
	delivery := &client.Delivery{Branch: "goworker/t_0001", Commit: "0123456789"}
	reply := client.WorkflowInfo{
		Name: "reply", Description: "Answers a customer.", Projects: []string{"shop"}, ChangesFiles: true, NeedsPerson: true, Actions: []string{"mail"},
		Inputs:  []client.WorkflowField{{Name: "mail", Type: "string", Required: true, Description: "The whole mail."}, {Name: "tone", Type: "string", Enum: []string{"formal", "warm"}}},
		Returns: []client.WorkflowField{{Name: "answer", Type: "string", Required: true}},
	}
	views := []struct {
		name  string
		value any
	}{
		{"hub without a configuration", client.HubStatus{MaxSlots: 3}},
		{"hub paused", client.HubStatus{Paused: true, PausedBy: "operator", PausedWhy: "lunch", Revision: new(string), MaxSlots: 3,
			AutonomyPaused: &client.Autonomy{By: "operator", Why: "night"},
			Held:           []client.HeldProject{{Project: "shop", Tasks: []string{"t_0001"}, NextActions: []string{"goworker recover show t_0001"}}}}},
		{"hub with full projects", client.HubStatus{Revision: new(string), ActiveTasks: []string{"t_0009"}, MaxSlots: 3, Queued: 3, Full: []client.FullProject{
			{Project: "shop", MaxParallel: 3, Waiting: 2, Tasks: []string{"t_0001", "t_0002", "t_0003"}, AwaitingApproval: []string{"t_0001", "t_0003"}},
			{Project: "web", MaxParallel: 1, Waiting: 1, Tasks: []string{"t_0009"}, AwaitingApproval: []string{}},
		}}},
		{"submitted", with(func(t *client.Task) { t.Status = client.TaskQueued })},
		{"submitted twice", with(func(t *client.Task) { t.Status, t.Deduplicated = client.TaskAwaitingApproval, true })},
		{"task succeeded", taskStatus{Task: with(func(t *client.Task) {
			t.Status, t.Delivery = client.TaskSucceeded, delivery
			t.Steps = []client.TaskStep{
				{StepID: "implement", Member: "ana", Provider: "claude", DurationMS: 23400, TokensIn: ptr(68007), TokensOut: ptr(2113), CostMicroUSD: ptr(66447)},
				{StepID: "review", Profile: "reviewer", Provider: "codex", DurationMS: 900},
			}
			t.Decisions = []client.TaskDecision{{Step: "size", Path: "small", By: client.DecidedByRules}}
		})}},
		{"task delivered", taskStatus{Task: with(func(t *client.Task) {
			t.Status, t.Delivery = client.TaskSucceeded, delivery
			t.Integration = &client.Integration{State: client.IntegrationDelivered}
		})}},
		{"task failed", taskStatus{Task: with(func(t *client.Task) { t.Status, t.Reason = client.TaskFailed, "check failed\n\x1b[2Jboom" })}},
		{"task paused", taskStatus{Task: with(func(t *client.Task) {
			t.Status, t.Reason, t.ResumeAt = client.TaskPaused, client.PauseProviderLimit, &at
			t.Question = &client.TaskDecision{Step: "size", Missing: []string{"input.amount"}, Paths: []client.DecisionPath{{Name: "small"}}}
		})}},
		{"task asks", taskStatus{Task: with(func(t *client.Task) {
			t.Status, t.Reason = client.TaskPaused, client.PauseAnswerNeeded
			t.AnswerNeeded = &client.AgentQuestion{Number: 1, Step: "write", Text: "Which order is it?\nI see 2 of them.\x1b[2J"}
		})}},
		{"workflows", client.WorkflowList{Workflows: []client.WorkflowInfo{reply, {Name: "build"}}}},
		{"no workflows", client.WorkflowList{}},
		{"workflow", reply},
		{"result with data", client.TaskResult{Task: "t_0001", Status: client.TaskSucceeded, Finished: true, Step: "write", Data: json.RawMessage(`{"answer":"Order 812 ships today."}`),
			Branch: "goworker/t_0001", Commit: "0123456789", ChangedFiles: []string{"a.go", "b.go"}, FilesOmitted: 1,
			Actions: []client.ActionResult{{Step: "pr", Name: "open_pull_request", Data: json.RawMessage(`{"url":"https://example.com/pull/3"}`)}, {Step: "mail", Name: "mail", Skipped: true}}}},
		{"result with text", client.TaskResult{Task: "t_0001", Status: client.TaskFailed, Finished: true, Text: "First line.\nSecond line.\x1b[2J", TextTruncated: true}},
		{"result that waits for an answer", client.TaskResult{Task: "t_0001", Status: client.TaskPaused, AnswerNeeded: &client.AgentQuestion{Number: 2, Step: "write", Text: "Which order is it?"}}},
		{"task interrupted", taskStatus{Task: with(func(t *client.Task) { t.Status = client.TaskInterrupted })}},
		{"list", client.TaskPage{Tasks: []client.Task{
			with(func(t *client.Task) { t.Status, t.Handled = client.TaskFailed, true }),
			with(func(t *client.Task) { t.Status, t.Superseded = client.TaskFailed, true }),
			with(func(t *client.Task) { t.Integration = &client.Integration{State: client.IntegrationDelivered} }),
			with(func(t *client.Task) {
				t.Status = client.TaskAwaitingApproval
				t.Inputs = json.RawMessage(`{"summary":"` + strings.Repeat("ñ", 80) + `"}`)
			}),
		}}},
		{"empty list", client.TaskPage{}},
		{"wait", client.TaskWait{ID: "t_0001", Status: client.TaskPaused, Reason: "login_required", NextActions: []string{"goworker resume"}}},
		{"accepted", client.Acceptance{Accepted: true}},
		{"not accepted", client.Acceptance{}},
		{"tree cancelled", client.Acceptance{Accepted: true, Cancelled: []string{"t_0001", "t_0002"}}},
		{"paused", client.PauseResult{Paused: true}},
		{"resumed", client.ResumeResult{Resumed: true}},
		{"not resumed", client.ResumeResult{}},
		{"autonomy paused", client.AutonomyResult{Paused: true}},
		{"autonomy resumed", client.AutonomyResult{}},
		{"approvals", client.ApprovalList{Approvals: []client.Approval{{ID: "ap_1", TaskID: "t_0001", Verdict: "approve", ExpiresAt: at}}}},
		{"no approvals", client.ApprovalList{}},
		{"approval", client.Approval{ID: "ap_1", TaskID: "t_0001", State: client.ApprovalPending, ExpiresAt: at, Verdict: "changes", Findings: "one\ntwo",
			Risk: &client.ApprovalRisk{Blocked: true, Reasons: []string{"a secret in a.go"}}}},
		{"approval sent back", client.Approval{ID: "ap_1", TaskID: "t_0001", State: client.ApprovalChangesRequested, Feedback: "add a test"}},
		{"delivery", client.Integration{State: client.IntegrationDelivered, Into: "main", Commit: "0123456789"}},
		{"delivery tried", client.Integration{State: client.IntegrationPending, Into: "main"}},
		{"delivery failed", client.Integration{State: client.IntegrationFailed, Into: "main", Reason: "merge conflict", Conflicts: []string{"a.go"}}},
		{"usage", client.UsageReport{Days: 7, Totals: []client.UsageTotal{
			{Day: "2026-12-22", Profile: "ana", Provider: "claude", Attempts: 2, TokensIn: 1200, TokensCached: 200, TokensOut: 30, CostMicroUSD: 1_250_000, DurationMS: 61_000},
			{Day: "2026-12-22", Profile: "bob", Provider: "codex", Attempts: 1, UnknownAttempts: 1, UnknownCostAttempts: 1, DurationMS: 1000},
		}}},
		{"no usage", client.UsageReport{Days: 7}},
		{"storage", client.StorageStats{TotalBytes: 3 << 30, FileCount: 7, EligibleBytes: 1536, ProtectedBytes: 12}},
		{"pruned", client.PruneResult{DryRun: true, PrunedCount: 2, PrunedBytes: 2 << 20}},
		{"triggers", client.TriggerList{Triggers: []client.Trigger{
			{ID: "nightly", Source: "schedule", Workflow: "implement", Project: "shop", NextAt: &at},
			{ID: "mail", Source: "mail", Workflow: "implement", Project: "shop", Failing: true, LastError: "sign-in refused", NextPollAt: &at},
			{ID: "hook", Source: "webhook", Workflow: "implement", Project: "shop", Paused: true},
		}}},
		{"no triggers", client.TriggerList{}},
		{"trial", client.TriggerTrial{Items: []client.TriggerTrialItem{
			{Item: "0123456789abcdef0123", Title: "Fix it", At: &at, Starts: true, TaskID: "t_0001"}, {Item: "12", Reason: "other_label"},
		}}},
		{"empty trial", client.TriggerTrial{}},
		{"events", client.EventList{Events: []client.Event{
			{Kind: "trigger_admitted", At: at, Data: json.RawMessage(`{"task_id":"t_0001"}`)},
			{Kind: "trigger_error", At: at, Data: json.RawMessage(`{"error":"no route"}`)},
		}}},
		{"no events", client.EventList{}},
		{"tokens", client.TokenList{Tokens: []client.Token{{Name: "ci", Scope: "operate", State: "active", ExpiresAt: at}}}},
		{"no tokens", client.TokenList{}},
		{"identity", client.Identity{Actor: client.Actor{Kind: "agent", Name: "ci"}, Scope: "operate", ExpiresAt: &at}},
		{"recovery", client.Recovery{Workspace: "/w", HasChanges: &yes, ProcessGroup: "gone", Actions: []string{"keep", "retry"}}},
		{"recovery without an answer", client.Recovery{ChangesError: "no folder", Reconciled: true}},
		{"recovered", client.RecoveryResult{Accepted: true, TaskID: "t_0002", Branch: "goworker/t_0001", Commit: "0123456789"}},
		{"not recovered", client.RecoveryResult{}},
	}
	var got strings.Builder
	for _, view := range views {
		got.WriteString("== " + view.name + "\n" + output{globals: "-g "}.view(view.value))
	}
	const path = "testdata/views.golden"
	if *updateReportGolden {
		if err := os.WriteFile(path, []byte(got.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got.String(), want)
	}
}

func TestEventLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	for _, tt := range []struct{ kind, data, want string }{
		{"running", `{"attempt_id":"at_1"}`, "running"},
		{"member_assigned", `{"member":"ana"}`, "member assigned to ana"},
		{"agent_tool_call", `{"step_id":"fix","tool":"Bash","text":"{\"command\":\"go test\\nx\"}"}`, "fix  uses Bash: go test"},
		{"agent_tool_call", `{"step_id":"fix","tool":"Ask","text":"{\"n\":1}"}`, `fix  uses Ask: {"n":1}`},
		{"agent_message", `{"step_id":"fix","text":"ok\ta\u001b[2J"}`, `fix  says: ok a\x1b[2J`},
		{"check_failed", `{"step":"fix.check","reason":"exit 1"}`, "fix.check  check failed: exit 1"},
		{"agent_tool_result", `{"text":"long"}`, ""},
		{"agent_usage", `{}`, ""},
		{"later_kind", `[]`, "later kind"},
	} {
		want := tt.want
		if want != "" {
			want = "10:00:00  " + want + "\n"
		}
		if got := eventLine(client.Event{Kind: tt.kind, Data: json.RawMessage(tt.data), At: at}, time.TimeOnly); got != want {
			t.Errorf("eventLine(%s %s) = %q, want %q", tt.kind, tt.data, got, want)
		}
	}
}
