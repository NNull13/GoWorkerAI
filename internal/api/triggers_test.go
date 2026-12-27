package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
)

func TestTriggerRoutes(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}})
	config := `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}},
		"triggers":{"test":{"source":"fire","project":"repo","target":{"workflow":"review"},"limits":{"max_open":1}}}
	}`
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(h, db, testOperatorToken)
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(method, path, strings.NewReader(body)))
		if w.Code != status {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, status)
		}
		return w.Body.Bytes()
	}

	const fire = "/triggers/test/fire"
	for _, route := range []string{fire, "/triggers/test/pause", "/triggers/test/resume"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"request_id":"none"}`)))
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "OPERATOR_TOKEN_REQUIRED") {
			t.Fatalf("POST %s without the token = %d %s", route, w.Code, w.Body)
		}
	}
	request(http.MethodPost, "/triggers/test/pause", "", http.StatusOK)
	if got := request(http.MethodPost, fire, `{"request_id":"one"}`, http.StatusConflict); !strings.Contains(string(got), "TRIGGER_PAUSED") {
		t.Fatalf("paused fire = %s", got)
	}
	request(http.MethodPost, "/triggers/test/resume", "", http.StatusOK)
	request(http.MethodPost, fire, `{"request_id":"one"}`, http.StatusOK)
	// A null data object is treated as absent, so the repeat is a duplicate.
	repeat := request(http.MethodPost, fire, `{"request_id":"one","data":null}`, http.StatusOK)
	var task client.Task
	if err := json.Unmarshal(repeat, &task); err != nil || !task.Deduplicated || task.Source != "trigger/test" {
		t.Fatalf("repeated task = %s, %v", repeat, err)
	}
	request(http.MethodPost, fire, `{"request_id":"two"}`, http.StatusTooManyRequests)
	request(http.MethodPost, fire, `{"request_id":"bad-data","data":[]}`, http.StatusBadRequest)
	raw := request(http.MethodGet, "/triggers", "", http.StatusOK)
	var list client.TriggerList
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Triggers) != 1 || list.Triggers[0].Paused || len(list.Triggers[0].Events) != 10 {
		t.Fatalf("trigger list = %s, %v", raw, err)
	}
	for _, event := range list.Triggers[0].Events {
		if event.TaskID != nil {
			t.Fatalf("expected a hub audit event, got %+v", event)
		}
	}
	if oldest := list.Triggers[0].Events[8:]; oldest[0].Kind != "trigger_resumed" || oldest[1].Kind != "trigger_paused" {
		t.Fatalf("pause audit = %+v", oldest)
	}
}

func TestTryTriggerRoute(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}})
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}}}`
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(h, db, testOperatorToken)
	for _, tt := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"schedule", `{"trigger":{"source":"schedule","project":"repo","cron":"0 9 * * *","target":{"workflow":"review"}}}`, http.StatusOK, `"starts":true`},
		{"not valid", `{"trigger":{"source":"schedule","project":"repo","cron":"x","target":{"workflow":"review"}}}`, http.StatusBadRequest, "CONFIG_INVALID"},
		{"unknown", `{"id":"nope"}`, http.StatusNotFound, "NOT_FOUND"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodPost, "/triggers/try", strings.NewReader(tt.body)))
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s = %d %s, want %d %s", tt.name, w.Code, w.Body, tt.status, tt.want)
		}
	}
}

func TestStartTriggerRoute(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}, Now: func() time.Time { return now }})
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}},
		"triggers":{"daily":{"source":"schedule","project":"repo","cron":"0 9 * * *","target":{"workflow":"review"}}}}`
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(h, db, testOperatorToken)
	for _, tt := range []struct {
		path, body string
		status     int
		want       string
	}{
		{"daily", `{}`, http.StatusOK, `"id":"t_0001"`},
		{"daily", `{}`, http.StatusOK, `"deduplicated":true`},
		{"daily", `{"item":"x"}`, http.StatusBadRequest, "INPUT_INVALID"},
		{"nope", `{}`, http.StatusNotFound, "NOT_FOUND"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodPost, "/triggers/"+tt.path+"/start", strings.NewReader(tt.body)))
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s %s = %d %s, want %d %s", tt.path, tt.body, w.Code, w.Body, tt.status, tt.want)
		}
	}
}

func TestWebhookRoutes(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}, StateDir: t.TempDir()})
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}},
		"triggers":{"orders":{"source":"webhook","project":"repo","limits":{"max_per_day":20},"target":{"workflow":"review"}}}}`
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	status := func(context.Context) (client.Webhooks, error) {
		return client.Webhooks{Reach: "computer", Port: 8765, Listening: true, Addresses: []string{"http://127.0.0.1:8765"}}, nil
	}
	for _, tt := range []struct {
		name, method, path string
		options            []Option
		status             int
		want               string
	}{
		{"new key", http.MethodPost, "/triggers/orders/key", nil, http.StatusOK, `{"key":"whsec_`},
		{"key of no trigger", http.MethodPost, "/triggers/nope/key", nil, http.StatusNotFound, "NOT_FOUND"},
		{"a daemon that never listens", http.MethodGet, "/webhooks", nil, http.StatusOK, `{"listening":false,"addresses":[],"triggers":[]}`},
		{"what the port does", http.MethodGet, "/webhooks", []Option{WithWebhooks(status)}, http.StatusOK, `"addresses":["http://127.0.0.1:8765"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			NewHandler(h, db, testOperatorToken, tt.options...).ServeHTTP(w, operatorRequest(tt.method, tt.path, nil))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Fatalf("answer = %d %s, want %d %s", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}
}
