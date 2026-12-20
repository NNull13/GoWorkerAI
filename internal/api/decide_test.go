package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestDecideRequestResolvesDecision(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		req  decideRequest
		want tasks.Decision
		bad  string
	}{
		{"legacy approve", decideRequest{Approve: &yes}, tasks.Approve, ""},
		{"legacy reject", decideRequest{Approve: &no}, tasks.Reject, ""},
		{"neither field rejects", decideRequest{}, tasks.Reject, ""},
		{"approve decision", decideRequest{Decision: "approve"}, tasks.Approve, ""},
		{"reject decision", decideRequest{Decision: "reject"}, tasks.Reject, ""},
		{"request changes", decideRequest{Decision: "request_changes", Feedback: "fix it"}, tasks.RequestChanges, ""},
		{"agreeing fields", decideRequest{Approve: &yes, Decision: "approve"}, tasks.Approve, ""},
		{"agreeing reject", decideRequest{Approve: &no, Decision: "reject"}, tasks.Reject, ""},
		{"approve true with reject", decideRequest{Approve: &yes, Decision: "reject"}, "", "disagree"},
		{"approve false with approve", decideRequest{Approve: &no, Decision: "approve"}, "", "disagree"},
		{"approve true with changes", decideRequest{Approve: &yes, Decision: "request_changes"}, "", "disagree"},
		{"approve false with changes", decideRequest{Approve: &no, Decision: "request_changes"}, "", "disagree"},
		{"unknown decision", decideRequest{Decision: "maybe"}, "", "unknown decision"},
		{"feedback with approve", decideRequest{Decision: "approve", Feedback: "x"}, "", "only valid with request_changes"},
		{"feedback without decision", decideRequest{Approve: &yes, Feedback: "x"}, "", "only valid with request_changes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.req.decision()
			if tc.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tc.bad) {
					t.Fatalf("decision() error = %v, want %q", err, tc.bad)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("decision() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestDecideEndpointRefusesDisagreeingFields(t *testing.T) {
	handler := NewHandler(nil, nil)
	for _, body := range []string{
		`{"approve":true,"decision":"request_changes","hash":"h","feedback":"x"}`,
		`{"approve":false,"decision":"approve","hash":"h"}`,
		`{"decision":"sideways","hash":"h"}`,
		`{"decision":"reject","hash":"h","reason":"no","feedback":"x"}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/approvals/ap_0001", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_REQUEST"`) {
			t.Errorf("%s: response = %d %s", body, response.Code, response.Body.String())
		}
	}
}

func TestRevisionErrorsMapToProblems(t *testing.T) {
	for _, tc := range []struct {
		kind   hub.ErrorKind
		status int
		code   string
	}{
		{hub.FeedbackInvalid, http.StatusBadRequest, "FEEDBACK_INVALID"},
		{hub.RevisionLimit, http.StatusConflict, "REVISION_LIMIT"},
	} {
		response := httptest.NewRecorder()
		respond(response, nil, &hub.Error{Kind: tc.kind, Err: errors.New("detail")})
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("kind %d: response = %d %s", tc.kind, response.Code, response.Body.String())
		}
	}
}

func TestWireApprovalCarriesRevisions(t *testing.T) {
	approval := tasks.Approval{
		ID: "ap_0002", TaskID: "t_0001", State: tasks.ChangesRequested, Expires: time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC),
		Revisions: 1, MaxRevisions: 2, Feedback: "rename it", Subject: []byte(`{}`),
	}
	assertJSONRoundTrip(t, wireApproval(approval), `{"id":"ap_0002","task_id":"t_0001","attempt_id":"","step":0,"hash":"","subject":{},"state":"changes_requested","expires":"2026-12-19T12:30:00Z","revisions":1,"max_revisions":2,"feedback":"rename it"}`)
}
