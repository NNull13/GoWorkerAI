package api

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

func TestStateWireFormat(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	t.Run("queued task", func(t *testing.T) {
		task := tasks.Task{
			ID: "t_0001", Seq: 1, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{"limit":10}`), Status: tasks.Queued,
		}
		assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0001","seq":1,"revision":"revision","workflow":"test","project":"project","inputs":{"limit":10},"status":"queued","step":0,"deduplicated":false,"handled":false}`)
	})
	t.Run("cancelling task", func(t *testing.T) {
		task := tasks.Task{
			ID: "t_0002", Seq: 2, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{}`), Status: tasks.Cancelling,
			Step: 1, AttemptID: "attempt", Reason: "requested", Deduplicated: true,
		}
		assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0002","seq":2,"revision":"revision","workflow":"test","project":"project","inputs":{},"status":"cancelling","step":1,"attempt_id":"attempt","reason":"requested","deduplicated":true,"handled":false}`)
	})
	t.Run("approval", func(t *testing.T) {
		approval := tasks.Approval{
			ID: "ap_0001", TaskID: "t_0001", AttemptID: "attempt", Step: 1,
			Hash: "subject-hash", Subject: json.RawMessage(`{"step":1}`),
			State: "pending", Expires: now,
		}
		assertJSONRoundTrip(t, wireApproval(approval), `{"id":"ap_0001","task_id":"t_0001","attempt_id":"attempt","step":1,"hash":"subject-hash","subject":{"step":1},"state":"pending","expires_at":"2026-12-19T12:30:00Z"}`)
	})
	t.Run("revision", func(t *testing.T) {
		revision := tasks.Revision{ID: "revision", Data: []byte("{}")}
		assertJSONRoundTrip(t, wireRevision(revision), `{"id":"revision","data":"e30="}`)
	})
	t.Run("event", func(t *testing.T) {
		event := tasks.Event{Seq: 7, Kind: "cancelled", Step: 1, Data: json.RawMessage(`{"reason":"requested"}`), At: now}
		id := "t_0001"
		assertJSONRoundTrip(t, wireEvent(event, &id), `{"seq":7,"task_id":"t_0001","kind":"cancelled","step":1,"data":{"reason":"requested"},"at":"2026-12-19T12:30:00Z"}`)
	})
}

func TestWireTaskLineage(t *testing.T) {
	task := tasks.Task{ID: "t_0002", Seq: 2, Inputs: json.RawMessage(`{}`), Status: tasks.Queued, Source: "agent", ParentID: "t_0001"}
	assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0002","seq":2,"revision":"","workflow":"","project":"","inputs":{},"status":"queued","step":0,"deduplicated":false,"source":"agent","parent_id":"t_0001","handled":false}`)
}

func TestWireTaskDelivery(t *testing.T) {
	task := tasks.Task{Inputs: json.RawMessage(`{}`), Status: tasks.Succeeded, Delivery: &tasks.Delivery{Branch: "goworker/t_0001", Commit: "commit"}}
	assertJSONRoundTrip(t, wireTask(task), `{"id":"","seq":0,"revision":"","workflow":"","project":"","inputs":{},"status":"succeeded","step":0,"delivery":{"branch":"goworker/t_0001","commit":"commit"},"deduplicated":false,"handled":false}`)
}

func TestWireTaskSteps(t *testing.T) {
	in, outTokens, cached, cost := int64(100), int64(25), int64(60), int64(0)
	steps := wireTaskSteps([]storage.StepUsage{
		{Step: 0, StepID: "write", Profile: "writer", Provider: "claude", Duration: 1200 * time.Millisecond, TokensIn: &in, TokensOut: &outTokens, Cached: &cached, CostMicroUSD: &cost},
		{Step: 1, StepID: "review", Profile: "reviewer", Provider: "fake", Duration: 300 * time.Millisecond},
	})
	assertJSONRoundTrip(t, steps, `[`+
		`{"step":0,"step_id":"write","profile":"writer","provider":"claude","duration_ms":1200,"tokens_in":100,"tokens_out":25,"tokens_cached":60,"cost_micro_usd":0},`+
		`{"step":1,"step_id":"review","profile":"reviewer","provider":"fake","duration_ms":300,"tokens_in":null,"tokens_out":null,"tokens_cached":null,"cost_micro_usd":null}]`)
}

func TestWireListPreservesEmptyShapes(t *testing.T) {
	assertJSONRoundTrip(t, wireList(nil, wireTask), "null")
	assertJSONRoundTrip(t, wireList([]tasks.Task{}, wireTask), "[]")
}

func assertJSONRoundTrip[T any](t *testing.T, value T, wire string) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != wire {
		t.Fatalf("encoded %s, want %s", encoded, wire)
	}
	var decoded T
	if err := json.Unmarshal([]byte(wire), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, value) {
		t.Fatalf("decoded %#v, want %#v", decoded, value)
	}
}

func TestWirePausedTaskAndUsage(t *testing.T) {
	at := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	task := tasks.Task{ID: "t_0001", Seq: 1, Inputs: json.RawMessage(`{}`), Status: tasks.Paused, ResumeAt: at, Reason: "limit"}
	assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0001","seq":1,"revision":"","workflow":"","project":"","inputs":{},"status":"paused","step":0,"reason":"limit","resume_at":"2026-12-19T12:30:00Z","deduplicated":false,"handled":false}`)

	zero := int64(0)
	report := reading.UsageReport{
		Days: 7,
		Attempts: []storage.AttemptUsage{
			{TaskID: "t_0001", Attempt: 1, Profile: "p", Provider: "fake", StartedAt: at, Duration: 1500 * time.Millisecond, TokensIn: &zero, TokensOut: &zero, Cached: &zero, Reasoning: &zero},
			{TaskID: "t_0001", Attempt: 2, Profile: "p", Provider: "fake", StartedAt: at},
		},
		Totals: []reading.UsageDay{{Day: "2026-12-19", Profile: "p", Provider: "fake", Attempts: 2, UnknownAttempts: 1, UnknownCostAttempts: 2, Duration: time.Second}},
		Models: []storage.ModelUsage{{Day: "2026-12-19", Provider: "fake", Members: []string{"ada"}, Attempts: 2,
			UnknownAttempts: 1, UnknownOutputAttempts: 1, UnknownCacheAttempts: 1, UnknownCostAttempts: 2, DurationMS: 2000}},
	}
	assertJSONRoundTrip(t, wireUsage(report), `{"days":7,"attempts":[`+
		`{"task_id":"t_0001","attempt":1,"profile":"p","provider":"fake","started_at":"2026-12-19T12:30:00Z","duration_ms":1500,"tokens_in":0,"tokens_out":0,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":null},`+
		`{"task_id":"t_0001","attempt":2,"profile":"p","provider":"fake","started_at":"2026-12-19T12:30:00Z","duration_ms":0,"tokens_in":null,"tokens_out":null,"tokens_cached":null,"tokens_reasoning":null,"cost_micro_usd":null}],`+
		`"totals":[{"day":"2026-12-19","profile":"p","provider":"fake","attempts":2,"unknown_attempts":1,"unknown_cost_attempts":2,"tokens_in":0,"tokens_out":0,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":0,"duration_ms":1000}],`+
		`"models":[{"day":"2026-12-19","provider":"fake","model":"","members":["ada"],"attempts":2,"unknown_attempts":1,"unknown_output_attempts":1,"unknown_cache_attempts":1,"unknown_cost_attempts":2,"tokens_in":0,"tokens_out":0,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":0,"duration_ms":2000}]}`)
	assertJSONRoundTrip(t, wireUsage(reading.UsageReport{Days: 7}), `{"days":7,"attempts":[],"totals":[],"models":[]}`)
}

func TestBrokerErrorsHTTP(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
	}{{tools.ErrNotGranted, 403}, {tools.ErrNeedsApproval, 403}, {tools.ErrInvalidInput, 400}, {tools.ErrUnknownTool, 404}, {tools.ErrTimeout, 504}} {
		w := httptest.NewRecorder()
		respond(w, nil, tt.err)
		if w.Code != tt.status {
			t.Errorf("%v: %d", tt.err, w.Code)
		}
	}
}

func TestWireApprovalCarriesRevisions(t *testing.T) {
	approval := tasks.Approval{
		ID: "ap_0002", TaskID: "t_0001", State: tasks.ChangesRequested, Expires: time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC),
		Revisions: 1, MaxRevisions: 2, Feedback: "rename it", Subject: []byte(`{}`),
	}
	assertJSONRoundTrip(t, wireApproval(approval), `{"id":"ap_0002","task_id":"t_0001","attempt_id":"","step":0,"hash":"","subject":{},"state":"changes_requested","expires_at":"2026-12-19T12:30:00Z","revisions":1,"max_revisions":2,"feedback":"rename it"}`)
}

func TestWireApprovalCarriesTheReviewerVerdict(t *testing.T) {
	long := strings.Repeat("é", client.MaxReportExcerptBytes)
	for _, tt := range []struct {
		name                  string
		subject               string
		wantVerdict, findings string
	}{
		{"no evidence", `{}`, "", ""},
		{"report text is not a handoff", `{"evidence":[{"step":"review","output":"{\"verdict\":\"changes\"}"}]}`, "", ""},
		{"latest handoff with a verdict wins", `{"evidence":[
			{"step":"review","handoff":true,"output":"{\"verdict\":\"changes\",\"findings\":\"old\"}"},
			{"step":"review2","handoff":true,"output":"{\"verdict\":\"approve\",\"findings\":\"fine\"}"},
			{"step":"notes","handoff":true,"output":"{\"summary\":\"no verdict\"}"}]}`, "approve", "fine"},
		{"summary stands in for findings", `{"evidence":[{"step":"review","handoff":true,"output":"{\"verdict\":\"changes\",\"summary\":\"add a test\"}"}]}`, "changes", "add a test"},
		{"findings are cut on a character boundary", `{"evidence":[{"step":"review","handoff":true,"output":"{\"verdict\":\"changes\",\"findings\":\"` + long + `\"}"}]}`,
			"changes", long[:client.MaxReportExcerptBytes]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := wireApproval(tasks.Approval{ID: "ap_0001", Subject: json.RawMessage(tt.subject)})
			if got.Verdict != tt.wantVerdict || got.Findings != tt.findings {
				t.Fatalf("verdict, findings = %q, %q; want %q, %q", got.Verdict, got.Findings, tt.wantVerdict, tt.findings)
			}
		})
	}
}

func TestWireApprovalCarriesTheRiskReasons(t *testing.T) {
	for _, tt := range []struct {
		name, subject string
		want          *client.ApprovalRisk
	}{
		{"no risk report", `{}`, nil},
		{"human", `{"risk":{"policy":"by_risk","outcome":"human","why":["the judge verdict is \"changes\""]}}`,
			&client.ApprovalRisk{Policy: "by_risk", Outcome: "human", Reasons: []string{`the judge verdict is "changes"`}}},
		{"blocked", `{"risk":{"policy":"never","outcome":"request_changes","why":["block secrets: private key in a.go"],
			"facts":[{"level":"block","rule":"secrets","detail":"private key in a.go"}]}}`,
			&client.ApprovalRisk{Policy: "never", Outcome: "request_changes", Blocked: true, Reasons: []string{"block secrets: private key in a.go"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := wireApproval(tasks.Approval{ID: "ap_0001", Subject: json.RawMessage(tt.subject)})
			if !reflect.DeepEqual(got.Risk, tt.want) {
				t.Fatalf("risk = %+v, want %+v", got.Risk, tt.want)
			}
		})
	}
}
