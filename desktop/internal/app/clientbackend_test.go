package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// recorder remembers the requests a stub daemon received.
type recorder struct {
	mu   sync.Mutex
	reqs []string
	body map[string]string
}

func (r *recorder) add(req *http.Request, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.body == nil {
		r.body = map[string]string{}
	}
	key := req.Method + " " + req.URL.Path
	r.reqs = append(r.reqs, key)
	r.body[key] = body
}

func (r *recorder) has(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range r.reqs {
		if k == key {
			return true
		}
	}
	return false
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func stubMux(rec *recorder) *http.ServeMux {
	at := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var b strings.Builder
			if r.Body != nil {
				buf := make([]byte, 4096)
				n, _ := r.Body.Read(buf)
				b.Write(buf[:n])
			}
			rec.add(r, b.String())
			h(w, r)
		}
	}
	mux.HandleFunc("GET /tasks", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, []client.Task{
			{ID: "t_1", Seq: 1, Status: client.TaskSucceeded, Inputs: json.RawMessage(`{}`)},
			{ID: "t_2", Seq: 2, Status: client.TaskAwaitingApproval, Step: 1, Inputs: json.RawMessage(`{}`)},
		})
	}))
	mux.HandleFunc("GET /tasks/{id}/events", wrap(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, []client.Event{{Seq: 1, Kind: "started", Data: json.RawMessage(`{"for":"` + r.PathValue("id") + `"}`), At: at}})
	}))
	mux.HandleFunc("GET /approvals", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, []client.Approval{{ID: "a_1", TaskID: "t_2", Hash: "fullhash", State: client.ApprovalPending, Subject: json.RawMessage(`{}`), Expires: at}})
	}))
	mux.HandleFunc("GET /hub", wrap(func(w http.ResponseWriter, _ *http.Request) {
		revision, active := "rev1", "t_2"
		reply(w, 200, client.HubStatus{Revision: &revision, ActiveTask: &active, ActiveTasks: []string{"t_1", "t_2"}, MaxSlots: 3, Queued: 3})
	}))
	mux.HandleFunc("POST /tasks", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 400, client.ErrorResponse{Code: "INPUT_INVALID", Message: "INPUT_INVALID at inputs.issue: required input is missing"})
	}))
	mux.HandleFunc("GET /config", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.Revision{ID: "rev1", Data: []byte(`{}`)})
	}))
	mux.HandleFunc("POST /approvals/{id}", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "a_gone" {
			reply(w, 404, map[string]string{"code": "NOT_FOUND", "message": "approval not found"})
			return
		}
		reply(w, 200, client.Acceptance{Accepted: true})
	}))
	mux.HandleFunc("POST /tasks/{id}/cancel", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_done" {
			reply(w, 409, map[string]string{"code": "CONFLICT", "message": "cannot cancel"})
			return
		}
		reply(w, 200, client.Acceptance{Accepted: true})
	}))
	mux.HandleFunc("POST /resume", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.ResumeResult{Resumed: true})
	}))
	return mux
}

func newStubBackend(t *testing.T) (*clientBackend, *recorder) {
	t.Helper()
	rec := &recorder{}
	dir := stubDaemon(t, stubMux(rec))
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	return NewClientBackend(api, dir, "Run: goworker serve"), rec
}

func TestSnapshotReadsTheDaemon(t *testing.T) {
	b, rec := newStubBackend(t)
	snap, err := b.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Mode != "live" || (snap.Hub.Revision == nil || *snap.Hub.Revision != "rev1") || snap.Hub.Paused {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if len(snap.Tasks) != 2 || snap.Tasks[1].Status != "awaiting_approval" {
		t.Fatalf("tasks = %+v", snap.Tasks)
	}
	if len(snap.Approvals) != 1 || snap.Approvals[0].Hash != "fullhash" {
		t.Fatalf("approvals = %+v", snap.Approvals)
	}
	if !rec.has("GET /hub") || snap.Hub.Queued != 3 || snap.Hub.ActiveTask == nil || *snap.Hub.ActiveTask != "t_2" {
		t.Fatalf("hub = %+v, requests = %v", snap.Hub, rec.reqs)
	}
}

func TestSnapshotCarriesEverySlotHolder(t *testing.T) {
	b, _ := newStubBackend(t)
	snap, err := b.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snap.Hub.ActiveTasks, []string{"t_1", "t_2"}) || snap.Hub.MaxSlots != 3 {
		t.Fatalf("hub = %+v", snap.Hub)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Hub struct {
			ActiveTasks []string `json:"active_tasks"`
			MaxSlots    int      `json:"max_slots"`
		} `json:"hub"`
	}
	if err := json.Unmarshal(raw, &view); err != nil || !slices.Equal(view.Hub.ActiveTasks, []string{"t_1", "t_2"}) || view.Hub.MaxSlots != 3 {
		t.Fatalf("snapshot JSON = %s, %v", raw, err)
	}
}

func TestSnapshotUsesHubPauseEvenWithInterruptedTasks(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, []client.Task{{ID: "t_1", Status: client.TaskInterrupted}})
	})
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, _ *http.Request) {
		at := time.Now()
		reply(w, 200, []client.Approval{
			{ID: "late", Expires: at.Add(time.Minute)},
			{ID: "older", Expires: at},
			{ID: "newer", Expires: at},
		})
	})
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		// The daemon reports an unpublished configuration as NOT_FOUND.
		reply(w, 404, client.ErrorResponse{Code: "NOT_FOUND", Message: "not found"})
	})
	mux.HandleFunc("GET /hub", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.HubStatus{Paused: false})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), dir, "")
	snap, err := b.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Hub.Paused || snap.Hub.Revision != nil {
		t.Fatalf("hub = %+v, want unpaused with no revision", snap.Hub)
	}
	if len(snap.Approvals) != 3 || snap.Approvals[0].ID != "older" || snap.Approvals[1].ID != "newer" || snap.Approvals[2].ID != "late" {
		t.Fatalf("approval order = %+v", snap.Approvals)
	}
}

func TestSubmitMapsValidationError(t *testing.T) {
	b, rec := newStubBackend(t)
	w := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(`{"workflow":"fix","project":"repo","inputs":{},"key":"once"}`))
	newTestHandler(t, b).ServeHTTP(w, request)
	var problem apiError
	if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &problem) != nil ||
		problem.Code != "INPUT_INVALID" || problem.Path != "inputs.issue" {
		t.Fatalf("submit: %d %s", w.Code, w.Body)
	}
	if body := rec.body["POST /tasks"]; !strings.Contains(body, `"key":"once"`) {
		t.Fatalf("submit body = %s", body)
	}
}

func TestDecideApprovalSendsTheFullHash(t *testing.T) {
	b, rec := newStubBackend(t)
	if err := b.DecideApproval(t.Context(), approvalDecision{ID: "a_1", Approve: true, Hash: "fullhash"}); err != nil {
		t.Fatal(err)
	}
	body := rec.body["POST /approvals/a_1"]
	if !strings.Contains(body, `"approve":true`) || !strings.Contains(body, `"hash":"fullhash"`) {
		t.Fatalf("approve body = %s", body)
	}
}

func TestRejectNeedsAReason(t *testing.T) {
	b, rec := newStubBackend(t)
	err := b.DecideApproval(t.Context(), approvalDecision{ID: "a_1", Hash: "fullhash", Reason: "  "})
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Code != "REASON_REQUIRED" || apiErr.status != http.StatusBadRequest {
		t.Fatalf("reject without a reason = %v", err)
	}
	if rec.has("POST /approvals/a_1") {
		t.Fatal("a rejection without a reason reached the daemon")
	}
	if err := b.DecideApproval(t.Context(), approvalDecision{ID: "a_1", Hash: "fullhash", Reason: " too risky "}); err != nil {
		t.Fatal(err)
	}
	body := rec.body["POST /approvals/a_1"]
	if !strings.Contains(body, `"approve":false`) || !strings.Contains(body, `"reason":"too risky"`) {
		t.Fatalf("reject body = %s", body)
	}
}

func TestApproveNeedsAHash(t *testing.T) {
	b, _ := newStubBackend(t)
	err := b.DecideApproval(t.Context(), approvalDecision{ID: "a_1", Approve: true})
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Code != "INVALID_REQUEST" {
		t.Fatalf("approve without a hash = %v", err)
	}
}

func TestCancelAndResume(t *testing.T) {
	b, rec := newStubBackend(t)
	if err := b.CancelTask(t.Context(), "t_2"); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeHub(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !rec.has("POST /tasks/t_2/cancel") || !rec.has("POST /resume") {
		t.Fatalf("requests = %v", rec.reqs)
	}
}

func TestAPIErrorsKeepCodeAndStatus(t *testing.T) {
	b, _ := newStubBackend(t)
	cases := map[string]error{
		"decide": b.DecideApproval(t.Context(), approvalDecision{ID: "a_gone", Approve: true, Hash: "h"}),
		"cancel": b.CancelTask(t.Context(), "t_done"),
		"empty":  b.CancelTask(t.Context(), ""),
	}
	want := map[string][2]any{
		"decide": {"NOT_FOUND", http.StatusNotFound},
		"cancel": {"CONFLICT", http.StatusConflict},
		"empty":  {"INVALID_REQUEST", http.StatusBadRequest},
	}
	for name, err := range cases {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != want[name][0] || apiErr.status != want[name][1] {
			t.Errorf("%s error = %#v", name, err)
		}
	}
}

func TestTransportErrorShowsTheHint(t *testing.T) {
	dir := shortDir(t) // nothing listens here
	b := NewClientBackend(client.New(client.SocketPath(dir)), dir, "Run: goworker serve")
	_, err := b.Snapshot(t.Context())
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Code != "DAEMON_UNAVAILABLE" || apiErr.status != http.StatusServiceUnavailable {
		t.Fatalf("snapshot error = %#v", err)
	}
	if !strings.Contains(apiErr.Message, "Run: goworker serve") {
		t.Fatalf("message %q lacks the hint", apiErr.Message)
	}
}

func TestSnapshotHonorsCancellation(t *testing.T) {
	b, _ := newStubBackend(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Snapshot(ctx); err == nil {
		t.Fatal("cancelled snapshot succeeded")
	}
}

func newTestHandler(t *testing.T, data backend) http.Handler {
	t.Helper()
	return NewAssetHandler(application.AssetFileServerFS(os.DirFS("../../frontend")), data, nil)
}

func TestAssetHandlerRoutes(t *testing.T) {
	b, rec := newStubBackend(t)
	h := newTestHandler(t, b)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	if w := do(http.MethodGet, "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Daemon") {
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
	if w := do(http.MethodPost, "/resume", ""); w.Code != 200 {
		t.Fatalf("resume: %d", w.Code)
	}
	if !rec.has("POST /resume") {
		t.Fatal("resume did not reach the daemon")
	}
}

func TestSnapshotRouteReportsAnUnreachableDaemon(t *testing.T) {
	b := NewClientBackend(client.New(client.SocketPath(shortDir(t))), "", "Run: goworker serve")
	w := httptest.NewRecorder()
	newTestHandler(t, b).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/snapshot.json", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "DAEMON_UNAVAILABLE") {
		t.Fatalf("response %d %s", w.Code, w.Body)
	}
}

func TestConfigBackend(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, client.Revision{ID: "rev", Data: []byte(`{"x":1}`)})
	})
	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		var req client.PublishConfigRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
			t.Errorf("request: %+v %v", req, err)
		}
		reply(w, 200, client.Revision{ID: "next", Data: []byte(`{}`)})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), dir, "")
	v, err := b.Config(t.Context())
	if err != nil || v.Revision != "rev" || string(v.Config) != `{"x":1}` {
		t.Fatalf("view: %+v %v", v, err)
	}
	v, err = b.PublishConfig(t.Context(), client.PublishConfigRequest{Expected: "rev", Config: json.RawMessage(`{}`), Confirm: true})
	if err != nil || v.Revision != "next" {
		t.Fatalf("publish: %+v %v", v, err)
	}
}

func TestConfigBackendWithoutActiveConfigAndErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 400, map[string]string{"code": "NO_ACTIVE_CONFIG", "message": "no configuration"})
	})
	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 409, map[string]string{"code": "AUTHORITY_CONFIRMATION", "message": "authority changed in profile agent"})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), dir, "")
	v, err := b.Config(t.Context())
	if err != nil || v.Revision != "" || v.Config != nil {
		t.Fatalf("view: %+v %v", v, err)
	}
	_, err = b.PublishConfig(t.Context(), client.PublishConfigRequest{Expected: "none", Config: json.RawMessage(`{}`)})
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.status != 409 || apiErr.Code != "AUTHORITY_CONFIRMATION" || apiErr.Message == "" {
		t.Fatalf("error: %#v", err)
	}
}

func TestConfigBackendWithoutPublishedRevision(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 404, map[string]string{"code": "NOT_FOUND", "message": "not found"})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), dir, "")
	v, err := b.Config(t.Context())
	if err != nil || v.Revision != "" || v.Config != nil {
		t.Fatalf("view: %+v %v", v, err)
	}
}
