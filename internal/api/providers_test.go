package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
)

func TestLimitsRoute(t *testing.T) {
	t.Parallel()
	h := hub.New(hub.Deps{
		ProviderProbes: map[string]func(context.Context) agents.Connection{"codex": func(context.Context) agents.Connection {
			return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
		}},
		LimitReaders: map[string]agents.LimitReader{"codex": func(context.Context) (agents.Limits, error) {
			return agents.Limits{Plan: "plus", Windows: []agents.LimitWindow{{Minutes: 300, UsedPercent: 31.26}}}, nil
		}},
	})
	handler := NewHandler(h, nil, testOperatorToken)
	for _, tt := range []struct {
		method, path string
		operator     bool
		want         int
	}{
		{http.MethodGet, "/limits", false, http.StatusUnauthorized},
		{http.MethodPost, "/limits", true, http.StatusMethodNotAllowed},
		{http.MethodGet, "/limits?refresh=0", true, http.StatusBadRequest},
		{http.MethodGet, "/limits?refresh=1&refresh=1", true, http.StatusBadRequest},
		{http.MethodGet, "/limits?refresh=1", true, http.StatusOK},
	} {
		r := httptest.NewRequest(tt.method, tt.path, http.NoBody)
		if tt.operator {
			r = operatorRequest(tt.method, tt.path, nil)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Fatalf("%s %s = %d %s, want %d", tt.method, tt.path, w.Code, w.Body, tt.want)
		}
		if tt.want == http.StatusOK {
			var report client.LimitsReport
			if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || len(report.Providers) != 3 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("limits = %s, %v", w.Body, err)
			}
			row := report.Providers[0]
			if row.ID != "codex" || row.Plan != "plus" || row.State != "ok" || row.ReadAt == nil ||
				len(row.Windows) != 1 || row.Windows[0].UsedPercent != 31.3 || row.Windows[0].ResetsAt != nil {
				t.Fatalf("codex = %+v", row)
			}
			if !strings.Contains(w.Body.String(), `"windows":[]`) || strings.Contains(w.Body.String(), `"resets_at"`) {
				t.Fatalf("limits = %s", w.Body)
			}
		}
	}
}

func TestProviderQueryValidation(t *testing.T) {
	s := &server{}
	for _, query := range []string{"refresh=0", "refresh=1&refresh=1", "other=1", "x=%zz"} {
		w := httptest.NewRecorder()
		r := operatorRequest(http.MethodGet, "/providers?"+query, nil)
		s.handleProviders(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q: got %d", query, w.Code)
		}
	}
}

func TestProvidersRouteGuardAndMethod(t *testing.T) {
	handler := NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken)
	for _, tt := range []struct {
		method, authorization string
		want                  int
	}{{http.MethodGet, "Bearer token", http.StatusUnauthorized}, {http.MethodPost, "Bearer " + testOperatorToken, http.StatusMethodNotAllowed}} {
		r := httptest.NewRequest(tt.method, "/providers", http.NoBody)
		if tt.authorization != "" {
			r.Header.Set("Authorization", tt.authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Errorf("%s: %d", tt.method, w.Code)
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
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/providers?refresh=1", nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	for _, part := range []string{`"id":"codex"`, `"version":null`, `"login_command":null`, `"quota":{"state":"available"}`} {
		if !strings.Contains(w.Body.String(), part) {
			t.Errorf("missing %s: %s", part, w.Body.String())
		}
	}
}

func TestModelsRoute(t *testing.T) {
	t.Parallel()
	h := hub.New(hub.Deps{
		ModelReaders: map[string]agents.ModelReader{
			"codex": func(context.Context) ([]agents.Model, error) {
				return []agents.Model{{ID: "model-id", Name: "Model Name"}}, nil
			},
			"claude": func(context.Context) ([]agents.Model, error) {
				return nil, agents.ErrModelCommand
			},
			"antigravity": func(context.Context) ([]agents.Model, error) {
				return nil, agents.ErrModelCLIAbsent
			},
		},
		ProviderProbes: map[string]func(context.Context) agents.Connection{
			"claude": func(context.Context) agents.Connection { return agents.Connection{Auth: agents.AuthSignedOut} },
		},
	})
	handler := NewHandler(h, nil, testOperatorToken)
	for _, tt := range []struct {
		path   string
		auth   bool
		status int
		want   string
	}{
		{"/models", false, http.StatusUnauthorized, ""},
		{"/models", true, http.StatusOK, `"state":"not_installed"`},
		{"/models/codex?refresh=1", true, http.StatusOK, `"models":[{"id":"model-id","name":"Model Name"}]`},
		{"/models/claude", true, http.StatusOK, `"state":"signed_out"`},
		{"/models/other", true, http.StatusBadRequest, ""},
		{"/models?refresh=0", true, http.StatusBadRequest, ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tt.path, http.NoBody)
		if tt.auth {
			req = operatorRequest(http.MethodGet, tt.path, nil)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Fatalf("%s = %d %s, want %d %s", tt.path, w.Code, w.Body, tt.status, tt.want)
		}
		if w.Code == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s missing no-store", tt.path)
		}
	}
}
