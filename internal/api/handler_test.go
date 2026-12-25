package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := NewHandler(nil, nil, testOperatorToken)
	for _, tt := range []struct {
		name, path, body, message string
	}{
		{"unknown field", "/tasks", `{"unknown":true}`, `json: unknown field "unknown"`},
		{"trailing JSON", "/config", "{} {}", "expected a single JSON request"},
		{"malformed JSON", "/approvals/id", "{", "unexpected EOF"},
		{"publication limit", "/config", strings.Repeat(" ", 2<<20) + "{}", "http: request body too large"},
		{"submission limit", "/tasks", strings.Repeat(" ", 128<<10) + "{}", "http: request body too large"},
		{"decision limit", "/approvals/id", strings.Repeat(" ", 32<<10) + "{}", "http: request body too large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, operatorRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			if response.Code != http.StatusBadRequest || response.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("response = %d %v, want JSON bad request", response.Code, response.Header())
			}
			want := fmt.Sprintf("{\"code\":\"INVALID_REQUEST\",\"message\":%q}\n", tt.message)
			if response.Body.String() != want {
				t.Errorf("body = %q, want %q", response.Body.String(), want)
			}
		})
	}
}

func TestUsageDaysQuery(t *testing.T) {
	for _, tt := range []struct {
		query string
		days  int
		bad   bool
	}{
		{"", 0, false}, {"days=30", 30, false}, {"days=500", 500, false},
		{"days=0", 0, true}, {"days=-1", 0, true}, {"days=x", 0, true},
		{"days=1&days=2", 0, true}, {"limit=1", 0, true},
	} {
		query, err := url.ParseQuery(tt.query)
		if err != nil {
			t.Fatal(err)
		}
		days, err := usageDays(query)
		if (err != nil) != tt.bad || days != tt.days {
			t.Errorf("usageDays(%q) = %d, %v", tt.query, days, err)
		}
	}
	for _, path := range []string{"/usage?days=0", "/team/work?days=0"} {
		response := httptest.NewRecorder()
		NewHandler(nil, nil, testOperatorToken).ServeHTTP(response, operatorRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_REQUEST") {
			t.Fatalf("%s = %d %s", path, response.Code, response.Body.String())
		}
	}
}

// operatorPaths lists every operator route.
var operatorPaths = func() (routes []struct{ method, path string }) {
	fill := strings.NewReplacer("{id}", "id", "{name}", "id", "{action}", "retry")
	for _, route := range (&server{}).operatorRoutes() {
		method, path, _ := strings.Cut(route.pattern, " ")
		routes = append(routes, struct{ method, path string }{method, fill.Replace(path)})
	}
	return routes
}()

func TestOperatorRoutesRequireOperatorToken(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	for _, route := range operatorPaths {
		for _, tt := range []struct {
			name    string
			headers []string
			status  int
			code    string
		}{
			{"missing", nil, http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED"},
			{"wrong", []string{"Bearer wrong-token"}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"prefix", []string{"Bearer " + testOperatorToken[:len(testOperatorToken)-1]}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"basic", []string{"Basic " + testOperatorToken}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"duplicate", []string{"Bearer " + testOperatorToken, "Bearer " + testOperatorToken}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
		} {
			t.Run(route.method+" "+route.path+" "+tt.name, func(t *testing.T) {
				r := httptest.NewRequest(route.method, route.path, strings.NewReader("{"))
				for _, header := range tt.headers {
					r.Header.Add("Authorization", header)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
					t.Fatalf("response = %d %s", w.Code, w.Body.String())
				}
			})
		}
		t.Run(route.method+" "+route.path+" valid", func(t *testing.T) {
			// A malformed body proves the request reached the route's handler.
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, operatorRequest(route.method, route.path, strings.NewReader("{")))
			if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestShutdownRoute(t *testing.T) {
	f := newTokenFixture(t)
	for _, tt := range []struct {
		name       string
		canStop    bool
		token      string
		wantStatus int
		wantCode   string
		wantStops  int
	}{
		{"operator", true, testOperatorToken, http.StatusOK, "", 1},
		{"scoped token", true, f.secret, http.StatusForbidden, "PERSON_REQUIRED", 0},
		{"no credential", true, "", http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED", 0},
		{"daemon that cannot stop", false, testOperatorToken, http.StatusNotImplemented, "SHUTDOWN_UNAVAILABLE", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stops := 0
			var options []Option
			if tt.canStop {
				options = append(options, WithShutdown(func() { stops++ }))
			}
			w := postJSON(NewHandler(f.hub, f.db, testOperatorToken, options...), "/shutdown", "", tt.token)
			if w.Code != tt.wantStatus || stops != tt.wantStops {
				t.Fatalf("response = %d %s, stops = %d, want %d and %d", w.Code, w.Body, stops, tt.wantStatus, tt.wantStops)
			}
			if tt.wantCode != "" {
				requireProblem(t, w, tt.wantStatus, tt.wantCode)
			} else if got := strings.TrimSpace(w.Body.String()); got != `{"accepted":true}` {
				t.Fatalf("body = %s", got)
			}
		})
	}
}

func TestEmptyOperatorTokenRefusesMutations(t *testing.T) {
	handler := NewHandler(nil, nil, "")
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		r := httptest.NewRequest(http.MethodPost, "/resume", http.NoBody)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%q: response = %d %s", auth, w.Code, w.Body.String())
		}
	}
}

func TestOperatorRoutesRejectForeignBearer(t *testing.T) {
	handler := NewHandler(nil, nil, testOperatorToken)
	for _, route := range operatorPaths {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			r := httptest.NewRequest(route.method, route.path, http.NoBody)
			r.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"OPERATOR_TOKEN_INVALID"`) {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// TestOperatorGuardFollowsTheMatchedRoute checks that authorization is bound
// to the handler the mux dispatches to, not to a decoded or cleaned path.
func TestOperatorGuardFollowsTheMatchedRoute(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	// Encoded separators decode to an agent path, but the mux matches the
	// escaped segments and dispatches to the operator handler.
	for _, target := range []string{
		"/approvals/..%2Fagent%2Fv1%2Fnotes",
		"/approvals/x%2F..%2F..%2Fagent%2Fv1%2Fnotes",
		"/tasks/..%2F..%2Fagent%2Fv1%2Fnotes/cancel",
		"/tasks/x%2F..%2F..%2Fagent%2Fv1%2Fx/recovery/retry",
	} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"decision":"approve"}`))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"OPERATOR_TOKEN_REQUIRED"`) {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
	// Dot segments never reach a handler: the mux redirects to the clean
	// path, whose handler is guarded in turn.
	for _, target := range []string{"/agent/v1/../approvals/id", "/agent/v1/x/../../resume"} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code < 300 || w.Code >= 400 {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
	for _, target := range []string{"/agent/v1/../approvals", "/agent/v1/x/../../tasks"} {
		r := operatorRequest(http.MethodGet, target, nil)
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code < 300 || w.Code >= 400 {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
}

func TestDecideRequestResolvesDecision(t *testing.T) {
	for _, tt := range []struct {
		name string
		req  client.DecisionRequest
		want tasks.Decision
		bad  string
	}{
		{"approve", client.DecisionRequest{Decision: "approve"}, tasks.Approve, ""},
		{"reject", client.DecisionRequest{Decision: "reject"}, tasks.Reject, ""},
		{"request changes", client.DecisionRequest{Decision: "request_changes", Feedback: "fix it"}, tasks.RequestChanges, ""},
		{"no decision", client.DecisionRequest{}, "", "decision is required"},
		{"unknown decision", client.DecisionRequest{Decision: "maybe"}, "", "unknown decision"},
		{"feedback with approve", client.DecisionRequest{Decision: "approve", Feedback: "x"}, "", "only valid with request_changes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decisionOf(tt.req)
			if tt.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tt.bad) {
					t.Fatalf("decision error = %v, want %q", err, tt.bad)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("decision = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

// A body without a decision must never reject the work.
func TestDecideEndpointRefusesUnclearBodies(t *testing.T) {
	handler := NewHandler(nil, nil, testOperatorToken)
	for _, body := range []string{
		`{"hash":"h"}`,
		`{"approve":true,"hash":"h"}`,
		`{"decision":"sideways","hash":"h"}`,
		`{"decision":"reject","hash":"h","reason":"no","feedback":"x"}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, "/approvals/ap_0001", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_REQUEST"`) {
			t.Errorf("%s: response = %d %s", body, response.Code, response.Body.String())
		}
	}
}

func TestRevisionErrorsMapToProblems(t *testing.T) {
	for _, tt := range []struct {
		kind   hub.ErrorKind
		status int
		code   string
	}{
		{hub.FeedbackInvalid, http.StatusBadRequest, "FEEDBACK_INVALID"},
		{hub.RevisionLimit, http.StatusConflict, "REVISION_LIMIT"},
	} {
		response := httptest.NewRecorder()
		respond(response, nil, &hub.Error{Kind: tt.kind, Err: errors.New("detail")})
		if response.Code != tt.status || !strings.Contains(response.Body.String(), `"code":"`+tt.code+`"`) {
			t.Errorf("kind %d: response = %d %s", tt.kind, response.Code, response.Body.String())
		}
	}
}

func TestAuthorityProblemChanges(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{{"AUTHORITY_CONFIRMATION", true}, {"OTHER", false}} {
		w := httptest.NewRecorder()
		problem(w, 409, tt.code, &hub.Error{Kind: hub.AuthorityConfirmation, Err: errors.New("changed"), Changes: []string{"profile/a", "workflow/b"}, Stops: []string{"t_0001"}})
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		got, ok := body["changes"]
		stops, listed := body["stops"]
		if ok != tt.want || listed != tt.want || (ok && (!reflect.DeepEqual(got, []any{"profile/a", "workflow/b"}) || !reflect.DeepEqual(stops, []any{"t_0001"}))) {
			t.Fatalf("%s: %v", tt.code, body)
		}
	}
}
