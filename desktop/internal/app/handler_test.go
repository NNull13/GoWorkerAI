package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

type configBackend struct {
	backend
	view    configView
	err     error
	request client.PublishConfigRequest
}

func (b *configBackend) Config(context.Context) (configView, error) { return b.view, b.err }
func (b *configBackend) PublishConfig(_ context.Context, r client.PublishConfigRequest) (configView, error) {
	b.request = r
	return b.view, b.err
}

func TestConfigRoutes(t *testing.T) {
	b := &configBackend{}
	h := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	cases := []struct {
		method, body string
		status       int
		code         string
	}{{"GET", "", 200, `"config":null`}, {"POST", `{"expected":"none","config":{},"confirm":true}`, 200, ""}, {"POST", `{"config":{},"extra":1}`, 400, "BAD_REQUEST"}, {"POST", `{"config":{}} {}`, 400, "BAD_REQUEST"}, {"POST", `{"config":null}`, 400, "BAD_REQUEST"}, {"POST", `{"config":{"x":"` + strings.Repeat("x", client.MaxPublishConfigBytes) + `"}}`, 413, "TOO_LARGE"}, {"PUT", "", 405, ""}}
	for _, c := range cases {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, "/config", strings.NewReader(c.body)))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.code) {
			t.Fatalf("%s: %d %s", c.method, w.Code, w.Body.String())
		}
		if c.status == 405 && w.Header().Get("Allow") != "GET, POST" {
			t.Fatal(w.Header())
		}
	}
	if !b.request.Confirm {
		t.Fatal("confirm lost")
	}
	for _, e := range []*apiError{{status: 409, Code: "AUTHORITY_CONFIRMATION", Changes: []string{"profile/a"}, Stops: []string{"t_7"}}, {status: 409, Code: "REVISION_CONFLICT"}, {status: 400, Code: "CONFIG_INVALID", Path: "agents.x"}} {
		b.err = e
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"config":{}}`)))
		if w.Code != e.status || !strings.Contains(w.Body.String(), e.Code) || !strings.Contains(w.Body.String(), e.Path) || (len(e.Changes) > 0 && !strings.Contains(w.Body.String(), e.Changes[0])) || (len(e.Stops) > 0 && !strings.Contains(w.Body.String(), `"stops":["t_7"]`)) {
			t.Fatal(w.Body.String())
		}
	}
}

type olderBackend struct {
	backend
	before string
	page   taskPage
}

func (b *olderBackend) OlderTasks(_ context.Context, before string) (taskPage, error) {
	b.before = before
	return b.page, nil
}

func TestOlderTasksRoute(t *testing.T) {
	b := &olderBackend{page: taskPage{Tasks: []task{{ID: "t_1", Seq: 1, Status: "succeeded"}}, Next: "t_1"}}
	h := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks?before=t_5", http.NoBody))
	if w.Code != http.StatusOK || b.before != "t_5" || !strings.Contains(w.Body.String(), `"next":"t_1"`) {
		t.Fatalf("GET /tasks = %d %s, before %q", w.Code, w.Body, b.before)
	}
}

func TestAssetHandlerRoutes(t *testing.T) {
	b, rec := newStubBackend(t)
	h := newTestHandler(t, b)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	if w := do(http.MethodGet, "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "GoWorkerAI") {
		t.Fatalf("frontend: %d", w.Code)
	}
	w := do(http.MethodGet, "/snapshot.json", "")
	var snap snapshot
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snap) != nil || snap.Mode != "live" {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/snapshot.json", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("snapshot write: %d", w.Code)
	}
	if w := do(http.MethodPost, "/approvals/a_1", `{"approve":true,"hash":"fullhash"}`); w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/approvals/a_1", `{"approve":false,"hash":"fullhash"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "REASON_REQUIRED") {
		t.Fatalf("reject without reason: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/approvals/a_1", `{"approve":true,"hash":"h","extra":1}`); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	if w := do(http.MethodPost, "/tasks/t_done/cancel", ""); w.Code != 409 {
		t.Fatalf("cancel conflict: %d", w.Code)
	}
	if w := do(http.MethodPost, "/tasks/t_2/cancel?tree=true", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"cancelled":["t_2","t_9"]`) {
		t.Fatalf("cancel tree: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/pause?reason=break", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"paused":true`) {
		t.Fatalf("pause: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/resume", ""); w.Code != 200 {
		t.Fatalf("resume: %d", w.Code)
	}
	if !rec.has("POST /resume") {
		t.Fatal("resume did not reach the daemon")
	}
}

func TestSnapshotRouteReportsAnUnreachableDaemon(t *testing.T) {
	b := NewClientBackend(client.New(client.SocketPath(shortDir(t))), daemon.Outage{Code: "DAEMON_START_FAILED", Message: "no start", Command: "goworker serve", Log: "daemon.log"})
	w := httptest.NewRecorder()
	newTestHandler(t, b).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/snapshot.json", http.NoBody))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "DAEMON_START_FAILED") {
		t.Fatalf("response %d %s", w.Code, w.Body)
	}
}

// A page of another site can send a form or plain text to this computer without asking first.
func TestOwnPageOnly(t *testing.T) {
	t.Parallel()
	const host = "localhost:8080"
	for _, tt := range []struct {
		name, method string
		header       map[string]string
		want         int
	}{
		{"own page", http.MethodPost, map[string]string{"Origin": "http://" + host, "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"own page in a browser without fetch metadata", http.MethodPost, map[string]string{"Origin": "http://" + host}, http.StatusOK},
		{"program of this computer", http.MethodPost, nil, http.StatusOK},
		{"other site", http.MethodPost, map[string]string{"Origin": "https://other.example", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"other site in a browser without fetch metadata", http.MethodPost, map[string]string{"Origin": "https://other.example"}, http.StatusForbidden},
		{"other port of this computer", http.MethodPost, map[string]string{"Origin": "http://localhost:3000", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"frame without an origin", http.MethodPost, map[string]string{"Origin": "null"}, http.StatusForbidden},
		{"link from another site", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reached := false
			handler := OwnPageOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			req := httptest.NewRequest(tt.method, "http://"+host+"/pause", http.NoBody)
			for name, value := range tt.header {
				req.Header.Set(name, value)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.want || reached != (tt.want == http.StatusOK) {
				t.Errorf("status %d, reached %t; want status %d", rec.Code, reached, tt.want)
			}
			if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
				t.Errorf("X-Frame-Options = %q, want DENY", got)
			}
		})
	}
}

type modelsBackend struct {
	backend
	provider string
	refresh  bool
}

func (b *modelsBackend) Models(_ context.Context, provider string, refresh bool) (client.ModelsReport, error) {
	b.provider, b.refresh = provider, refresh
	return client.ModelsReport{Providers: []client.ProviderModels{
		{ID: provider, State: "ok", Models: []client.AvailableModel{{ID: "sample", Name: "Sample"}}},
	}}, nil
}

func TestModelsRouteForwardsRefresh(t *testing.T) {
	t.Parallel()
	b := &modelsBackend{}
	h := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/models/claude?refresh=1", http.NoBody))
	if w.Code != http.StatusOK || b.provider != "claude" || !b.refresh ||
		w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"id":"sample","name":"Sample"`) {
		t.Fatalf("models = %d %s, provider=%q refresh=%v", w.Code, w.Body, b.provider, b.refresh)
	}
}
