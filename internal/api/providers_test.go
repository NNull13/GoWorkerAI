package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
)

func TestProviderQueryValidation(t *testing.T) {
	s := &server{}
	for _, query := range []string{"refresh=0", "refresh=1&refresh=1", "other=1", "x=%zz"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/providers?"+query, http.NoBody)
		s.handleProviders(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q: got %d", query, w.Code)
		}
	}
}

func TestProvidersRouteGuardAndMethod(t *testing.T) {
	handler := NewHandler(nil, nil, testOperatorToken)
	for _, tc := range []struct {
		method, authorization string
		want                  int
	}{{http.MethodGet, "Bearer token", http.StatusUnauthorized}, {http.MethodPost, "Bearer " + testOperatorToken, http.StatusMethodNotAllowed}} {
		r := httptest.NewRequest(tc.method, "/providers", http.NoBody)
		if tc.authorization != "" {
			r.Header.Set("Authorization", tc.authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: %d", tc.method, w.Code)
		}
	}
}

func TestProvidersResponse(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/providers?refresh=1", http.NoBody))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	for _, part := range []string{`"id":"codex"`, `"version":null`, `"login_command":null`, `"quota":{"state":"available"}`} {
		if !strings.Contains(w.Body.String(), part) {
			t.Errorf("missing %s: %s", part, w.Body.String())
		}
	}
}
