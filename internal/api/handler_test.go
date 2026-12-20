package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		{"GET", "/tasks/id"}, {"GET", "/tasks/id/events"}, {"POST", "/tasks/id/cancel"},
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
