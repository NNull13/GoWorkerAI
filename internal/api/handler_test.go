package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := NewHandler(nil, nil)
	for _, tc := range []struct {
		name, path, body, message string
	}{
		{"unknown field", "/tasks", `{"unknown":true}`, `json: unknown field "unknown"`},
		{"trailing JSON", "/config", "{} {}", "expected a single JSON request"},
		{"malformed JSON", "/approvals/id", "{", "unexpected EOF"},
		{"publication limit", "/config", strings.Repeat(" ", 2<<20) + "{}", "http: request body too large"},
		{"submission limit", "/tasks", strings.Repeat(" ", 128<<10) + "{}", "http: request body too large"},
		{"decision limit", "/approvals/id", strings.Repeat(" ", 32<<10) + "{}", "http: request body too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
			if response.Code != http.StatusBadRequest || response.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("response = %d %v, want JSON bad request", response.Code, response.Header())
			}
			want := fmt.Sprintf("{\"code\":\"INVALID_REQUEST\",\"message\":%q}\n", tc.message)
			if response.Body.String() != want {
				t.Errorf("body = %q, want %q", response.Body.String(), want)
			}
		})
	}
}

func TestUsageDaysQuery(t *testing.T) {
	for _, tc := range []struct {
		query string
		days  int
		bad   bool
	}{
		{"", 0, false}, {"days=30", 30, false}, {"days=500", 500, false},
		{"days=0", 0, true}, {"days=-1", 0, true}, {"days=x", 0, true},
		{"days=1&days=2", 0, true}, {"limit=1", 0, true},
	} {
		query, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		days, err := usageDays(query)
		if (err != nil) != tc.bad || days != tc.days {
			t.Errorf("usageDays(%q) = %d, %v", tc.query, days, err)
		}
	}
	response := httptest.NewRecorder()
	NewHandler(nil, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/usage?days=0", nil))
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
}

func TestOperatorRoutesRejectBearer(t *testing.T) {
	routes := []struct{ method, path string }{
		{"GET", "/config"}, {"POST", "/config"}, {"GET", "/events"},
		{"GET", "/hub"}, {"GET", "/tasks"}, {"POST", "/tasks"},
		{"GET", "/tasks/id"}, {"GET", "/tasks/id/events"}, {"POST", "/tasks/id/cancel"}, {"POST", "/tasks/id/handle"},
		{"GET", "/approvals"}, {"GET", "/approvals/id"}, {"POST", "/approvals/id"},
		{"GET", "/usage"}, {"POST", "/resume"},
	}
	handler := NewHandler(nil, nil)
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			r := httptest.NewRequest(route.method, route.path, nil)
			r.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"FORBIDDEN_AGENT"`) {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestOperatorGuardJudgesTheCleanedPath(t *testing.T) {
	handler := NewHandler(nil, nil)
	for _, target := range []string{"/agent/v1/../approvals", "/agent/v1/./../hub", "/agent/v1/x/../../tasks"} {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"FORBIDDEN_AGENT"`) {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
}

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

func TestAuthorityProblemChanges(t *testing.T) {
	for _, tc := range []struct {
		code string
		want bool
	}{{"AUTHORITY_CONFIRMATION", true}, {"OTHER", false}} {
		w := httptest.NewRecorder()
		problem(w, 409, tc.code, &hub.Error{Kind: hub.AuthorityConfirmation, Err: errors.New("changed"), Changes: []string{"profile/a", "workflow/b"}})
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		got, ok := body["changes"]
		if ok != tc.want || (ok && !reflect.DeepEqual(got, []any{"profile/a", "workflow/b"})) {
			t.Fatalf("%s: %v", tc.code, body)
		}
	}
}
