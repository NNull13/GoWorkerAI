package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func triggerDaemon(t *testing.T) (*ClientBackend, *recorder) {
	t.Helper()
	rec := &recorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /triggers", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		reply(w, http.StatusOK, client.TriggerList{Triggers: []client.Trigger{
			{ID: "nightly", Source: "schedule", Project: "repo", Workflow: "fix", Failures: 1, LastError: "boom", NextAt: new(time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)),
				Events: []client.Event{{Seq: 4, Kind: "trigger_admitted"}}},
			{ID: "deploy", Source: "fire", Project: "repo", Workflow: "ship", Paused: true},
		}})
	})
	for _, action := range []string{"pause", "resume"} {
		mux.HandleFunc("POST /triggers/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			rec.add(r, "")
			if r.PathValue("id") == "gone" {
				reply(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "message": "trigger gone"})
				return
			}
			reply(w, http.StatusOK, client.Acceptance{Accepted: true})
		})
	}
	mux.HandleFunc("POST /triggers/{id}/fire", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.add(r, string(body))
		if r.PathValue("id") == "nightly" {
			reply(w, http.StatusConflict, map[string]string{"code": "TRIGGER_PAUSED", "message": "trigger is paused"})
			return
		}
		reply(w, http.StatusOK, client.Task{ID: "t_7", Status: client.TaskQueued, Source: "trigger/" + r.PathValue("id")})
	})
	mux.HandleFunc("POST /triggers/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.add(r, string(body))
		reply(w, http.StatusOK, client.Task{ID: "t_8", Status: client.TaskQueued, Deduplicated: true})
	})
	mux.HandleFunc("GET /webhooks", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		reply(w, http.StatusOK, client.Webhooks{Reach: "computer", Listening: true})
	})
	mux.HandleFunc("POST /triggers/{id}/key", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") == "gone" {
			reply(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "message": "trigger gone"})
			return
		}
		reply(w, http.StatusOK, client.WebhookKey{Key: "whsec_x"})
	})
	mux.HandleFunc("POST /triggers/try", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.add(r, string(body))
		reply(w, http.StatusOK, client.TriggerTrial{Items: []client.TriggerTrialItem{{Item: "7-1", Reason: "conditions"}}})
	})
	dir := stubDaemon(t, mux)
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	return NewClientBackend(api, daemon.Outage{}), rec
}

func TestTriggersBackend(t *testing.T) {
	b, rec := triggerDaemon(t)
	list, err := b.Triggers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != "nightly" || list[0].LastError != "boom" || list[0].Failures != 1 || len(list[0].Events) != 1 {
		t.Fatalf("triggers = %+v", list)
	}
	if list[0].NextAt == nil || list[0].NextAt.Hour() != 9 {
		t.Fatalf("the next time of the schedule is lost: %+v", list[0])
	}
	if list[1].Events == nil || !list[1].Paused {
		t.Fatalf("a trigger without events must list an empty array: %+v", list[1])
	}
	if err := b.SetTriggerPaused(t.Context(), "deploy", false); err != nil {
		t.Fatal(err)
	}
	if err := b.SetTriggerPaused(t.Context(), "nightly", true); err != nil {
		t.Fatal(err)
	}
	if !rec.has("POST /triggers/deploy/resume") || !rec.has("POST /triggers/nightly/pause") {
		t.Fatalf("requests = %v", rec.reqs)
	}
	var apiErr *apiError
	if err := b.SetTriggerPaused(t.Context(), "gone", true); !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" {
		t.Fatalf("missing trigger error = %#v", err)
	}

	fired, err := b.FireTrigger(t.Context(), "deploy")
	if err != nil || fired.ID != "t_7" || fired.Source != "trigger/deploy" {
		t.Fatalf("fire = %+v, %v", fired, err)
	}
	var req client.FireTriggerRequest
	if err := json.Unmarshal([]byte(rec.body["POST /triggers/deploy/fire"]), &req); err != nil || !strings.HasPrefix(req.RequestID, "desktop-") {
		t.Fatalf("fire body = %q, %v", rec.body["POST /triggers/deploy/fire"], err)
	}
	if _, err := b.FireTrigger(t.Context(), "nightly"); !errors.As(err, &apiErr) || apiErr.Code != "TRIGGER_PAUSED" || apiErr.status != http.StatusConflict {
		t.Fatalf("paused fire error = %#v", err)
	}
}

func TestTriggerRoutes(t *testing.T) {
	b, rec := triggerDaemon(t)
	h := NewAssetHandler(http.NotFoundHandler(), b, nil, nil)
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/triggers", `"id":"nightly"`},
		{"POST", "/triggers/deploy/pause", `"accepted":true`},
		{"POST", "/triggers/deploy/resume", `"accepted":true`},
		{"POST", "/triggers/deploy/fire", `"id":"t_7"`},
		{"POST", "/triggers/orders/key", `"key":"whsec_x"`},
		{"GET", "/webhooks", `"reach":"computer","listening":true`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, http.NoBody))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), c.want) {
			t.Fatalf("%s %s = %d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
	if !rec.has("POST /triggers/deploy/fire") {
		t.Fatalf("requests = %v", rec.reqs)
	}
	const tried = `{"trigger":{"source":"mail"},"password":"p"}`
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/triggers/try", strings.NewReader(tried)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reason":"conditions"`) || rec.body["POST /triggers/try"] != tried {
		t.Fatalf("try = %d %s, sent %s", w.Code, w.Body, rec.body["POST /triggers/try"])
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/triggers/deploy/start", strings.NewReader(`{"item":"7-1"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deduplicated":true`) || rec.body["POST /triggers/deploy/start"] != `{"item":"7-1"}` {
		t.Fatalf("start = %d %s, sent %s", w.Code, w.Body, rec.body["POST /triggers/deploy/start"])
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/triggers/nightly/fire", http.NoBody))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TRIGGER_PAUSED") {
		t.Fatalf("paused fire = %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/triggers/gone/key", http.NoBody))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "NOT_FOUND") {
		t.Fatalf("key of a trigger that is gone = %d %s", w.Code, w.Body)
	}
}
