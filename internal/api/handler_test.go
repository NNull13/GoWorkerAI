package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
