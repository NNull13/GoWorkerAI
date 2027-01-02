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

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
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
		reply(w, 200, client.TaskPage{Tasks: []client.Task{
			{ID: "t_1", Seq: 1, Status: client.TaskSucceeded, Inputs: json.RawMessage(`{}`)},
			{ID: "t_2", Seq: 2, Status: client.TaskAwaitingApproval, Step: 1, Inputs: json.RawMessage(`{}`)},
		}, Next: "t_1"})
	}))
	mux.HandleFunc("GET /tasks/{id}", wrap(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, client.Task{ID: r.PathValue("id"), Workflow: "fix", Project: "app", Inputs: json.RawMessage(`{"n":9007199254740993}`), Status: client.TaskFailed})
	}))
	mux.HandleFunc("GET /tasks/{id}/events", wrap(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, client.EventList{Events: []client.Event{{Seq: 1, Kind: "started", Data: json.RawMessage(`{"for":"` + r.PathValue("id") + `"}`), At: at}}})
	}))
	mux.HandleFunc("GET /approvals", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.ApprovalList{Approvals: []client.Approval{{ID: "a_1", TaskID: "t_2", Hash: "fullhash", State: client.ApprovalPending, Subject: json.RawMessage(`{}`), ExpiresAt: at}}})
	}))
	mux.HandleFunc("GET /limits", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, r.URL.RawQuery)
		reply(w, http.StatusOK, client.LimitsReport{Providers: []client.ProviderLimits{{
			ID: "codex", State: "ok", Windows: []client.LimitWindow{{Minutes: 300, UsedPercent: 26.5}},
		}}})
	})
	mux.HandleFunc("GET /hub", wrap(func(w http.ResponseWriter, _ *http.Request) {
		revision := "rev1"
		reply(w, 200, client.HubStatus{Revision: &revision, ActiveTasks: []string{"t_1", "t_2"}, MaxSlots: 3, Queued: 3})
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
		if r.URL.Query().Get("tree") == "true" {
			reply(w, 200, client.Acceptance{Accepted: true, Cancelled: []string{r.PathValue("id"), "t_9"}})
			return
		}
		reply(w, 200, client.Acceptance{Accepted: true})
	}))
	mux.HandleFunc("POST /tasks/{id}/repin", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.Task{ID: "t_2", Status: client.TaskReady})
	}))
	mux.HandleFunc("POST /decisions/try", wrap(func(w http.ResponseWriter, _ *http.Request) {
		if strings.Contains(rec.body["POST /decisions/try"], `"decision":{}`) {
			reply(w, 400, client.ErrorResponse{Code: "CONFIG_INVALID", Message: "a decision needs at least one path"})
			return
		}
		reply(w, 200, client.TaskDecision{Path: "big", By: "rules"})
	}))
	mux.HandleFunc("POST /tasks/{id}/path", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_conflict" {
			reply(w, 409, client.ErrorResponse{Code: "CONFLICT", Message: "the task does not wait for a path"})
			return
		}
		reply(w, 200, client.Task{ID: "t_1", Status: client.TaskReady})
	}))
	mux.HandleFunc("POST /tasks/{id}/answer", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_conflict" {
			reply(w, 409, client.ErrorResponse{Code: "CONFLICT", Message: "the task does not wait for an answer"})
			return
		}
		reply(w, 200, client.Task{ID: "t_1", Status: client.TaskReady})
	}))
	mux.HandleFunc("POST /tasks/{id}/resolve", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_done" {
			reply(w, 409, client.ErrorResponse{Code: "CONFLICT", Message: "no delivery conflict"})
			return
		}
		reply(w, 200, client.Task{ID: "t_fix", Status: client.TaskReady, Resolves: r.PathValue("id"), ResolvedBy: []string{"t_followup"}})
	}))
	mux.HandleFunc("POST /tasks/{id}/deliver", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_conflict" {
			reply(w, 409, client.ErrorResponse{Code: "DELIVERY_FAILED", Message: "the merge conflicts in a.go"})
			return
		}
		reply(w, 200, client.Integration{State: client.IntegrationDelivered, Into: "develop"})
	}))
	mux.HandleFunc("POST /tasks/{id}/handle", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_open" {
			reply(w, 409, client.ErrorResponse{Code: "CONFLICT", Message: "the task is not finished"})
			return
		}
		reply(w, 200, client.Acceptance{Accepted: true})
	}))
	mux.HandleFunc("POST /autonomy/pause", wrap(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, r.URL.RawQuery)
		reply(w, 200, client.AutonomyResult{Paused: true})
	}))
	mux.HandleFunc("POST /start-approval", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.StartApproval{On: true})
	}))
	mux.HandleFunc("POST /tasks/{id}/start", wrap(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_conflict" {
			reply(w, 409, client.ErrorResponse{Code: "CONFLICT", Message: "it does not wait"})
			return
		}
		reply(w, 200, client.Task{ID: r.PathValue("id")})
	}))
	mux.HandleFunc("POST /autonomy/resume", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.AutonomyResult{})
	}))
	mux.HandleFunc("POST /pause", wrap(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, r.URL.RawQuery)
		reply(w, 200, client.PauseResult{Paused: true})
	}))
	mux.HandleFunc("POST /resume", wrap(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.ResumeResult{Resumed: true})
	}))
	return mux
}

func newStubBackend(t *testing.T) (*ClientBackend, *recorder) {
	t.Helper()
	rec := &recorder{}
	dir := stubDaemon(t, stubMux(rec))
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	return NewClientBackend(daemonClient, daemon.Outage{Code: "DAEMON_START_FAILED", Message: "no start", Command: "goworker serve", Log: "daemon.log"}), rec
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
	if len(snap.Tasks) != 2 || snap.Tasks[1].Status != "awaiting_approval" || snap.Next != "t_1" {
		t.Fatalf("tasks = %+v", snap.Tasks)
	}
	if len(snap.Approvals) != 1 || snap.Approvals[0].Hash != "fullhash" {
		t.Fatalf("approvals = %+v", snap.Approvals)
	}
	if !rec.has("GET /hub") || snap.Hub.Queued != 3 || !slices.Equal(snap.Hub.ActiveTasks, []string{"t_1", "t_2"}) {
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
		reply(w, 200, client.TaskPage{Tasks: []client.Task{{ID: "t_1", Status: client.TaskInterrupted}}})
	})
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, _ *http.Request) {
		at := time.Now()
		reply(w, 200, client.ApprovalList{Approvals: []client.Approval{
			{ID: "late", ExpiresAt: at.Add(time.Minute)},
			{ID: "older", ExpiresAt: at},
			{ID: "newer", ExpiresAt: at},
		}})
	})
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		// The daemon reports an unpublished configuration as NOT_FOUND.
		reply(w, 404, client.ErrorResponse{Code: "NOT_FOUND", Message: "not found"})
	})
	mux.HandleFunc("GET /hub", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, client.HubStatus{Paused: false})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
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
	if !strings.Contains(body, `"decision":"approve"`) || !strings.Contains(body, `"hash":"fullhash"`) {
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
	if !strings.Contains(body, `"decision":"reject"`) || !strings.Contains(body, `"reason":"too risky"`) {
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
	if err := b.RepinTask(t.Context(), "t_2"); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeHub(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !rec.has("POST /tasks/t_2/cancel") || !rec.has("POST /tasks/t_2/repin") || !rec.has("POST /resume") {
		t.Fatalf("requests = %v", rec.reqs)
	}
}

func TestResolveRoute(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		id, body string
		status   int
		want     string
	}{
		{"t_conflict", `{"into":"develop"}`, http.StatusOK, `"resolves":"t_conflict"`},
		{"t_done", `{}`, http.StatusConflict, "CONFLICT"},
		{"t_bad", `{"into":`, http.StatusBadRequest, ""},
		{"t_large", `{"into":"` + strings.Repeat("a", client.MaxResolveConflictBytes) + `"}`, http.StatusBadRequest, ""},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/"+tt.id+"/resolve", strings.NewReader(tt.body)))
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("resolve %s = %d %s, want %d %s", tt.id, w.Code, w.Body, tt.status, tt.want)
		}
		if tt.status == http.StatusOK && (!strings.Contains(w.Body.String(), `"id":"t_fix"`) || !strings.Contains(w.Body.String(), `"resolved_by":["t_followup"]`)) {
			t.Errorf("mapped task = %s", w.Body)
		}
	}
	rec.mu.Lock()
	got := rec.body["POST /tasks/t_conflict/resolve"]
	rec.mu.Unlock()
	if got != `{"into":"develop"}` {
		t.Errorf("forwarded body = %s", got)
	}
	if rec.has("POST /tasks/t_bad/resolve") || rec.has("POST /tasks/t_large/resolve") {
		t.Fatal("invalid body reached daemon")
	}
}

func TestDeliverRoute(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		id, body string
		status   int
		want     string
	}{
		{"t_1", `{"into":"main","confirm_protected":"main"}`, http.StatusOK, `"state":"delivered"`},
		{"t_conflict", `{"into":"develop"}`, http.StatusConflict, "DELIVERY_FAILED"},
		{"t_1", `{"push":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/"+tt.id+"/deliver", strings.NewReader(tt.body)))
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("deliver %s %s = %d %s, want %d %s", tt.id, tt.body, w.Code, w.Body, tt.status, tt.want)
		}
	}
	if body := rec.body["POST /tasks/t_1/deliver"]; !strings.Contains(body, `"confirm_protected":"main"`) {
		t.Errorf("forwarded body = %s, want the confirmation", body)
	}
}

func TestChoosePathRoute(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		name, id, body string
		status         int
		want           string
	}{
		{"chosen", "t_1", `{"decision":"route","path":"big"}`, http.StatusOK, `"accepted":true`},
		{"somebody else chose", "t_conflict", `{"decision":"route","path":"big"}`, http.StatusConflict, "CONFLICT"},
		{"unknown field", "t_1", `{"path":"big","force":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"body over the limit", "t_1", `{"path":"` + strings.Repeat("x", client.MaxChoosePathBytes) + `"}`, http.StatusBadRequest, "http: request body too large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/"+tt.id+"/path", strings.NewReader(tt.body)))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("answer = %d %s, want %d %s", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}
	if body := rec.body["POST /tasks/t_1/path"]; body != `{"decision":"route","path":"big"}` {
		t.Errorf("forwarded body = %s", body)
	}
}

func TestAnswerTaskRoute(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		name, id, body string
		status         int
		want           string
	}{
		{"answered", "t_1", `{"number":1,"answer":"order 812"}`, http.StatusOK, `"accepted":true`},
		{"somebody else answered", "t_conflict", `{"number":1,"answer":"order 812"}`, http.StatusConflict, "CONFLICT"},
		{"unknown field", "t_1", `{"answer":"order 812","force":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"body over the limit", "t_1", `{"answer":"` + strings.Repeat("x", client.MaxAnswerTaskBytes) + `"}`, http.StatusBadRequest, "http: request body too large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/"+tt.id+"/answer", strings.NewReader(tt.body)))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("answer = %d %s, want %d %s", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}
	if body := rec.body["POST /tasks/t_1/answer"]; body != `{"number":1,"answer":"order 812"}` {
		t.Errorf("forwarded body = %s", body)
	}
}

func TestStartApprovalRoutes(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		name, path, body string
		status           int
		want             string
	}{
		{"turned on", "/start-approval", `{"on":true}`, http.StatusOK, `"on":true`},
		{"unknown switch", "/start-approval", `{"off":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"rejected", "/tasks/t_1/start", `{"decision":"reject","reason":"too big"}`, http.StatusOK, `"accepted":true`},
		{"answered before", "/tasks/t_conflict/start", `{"decision":"approve"}`, http.StatusConflict, "CONFLICT"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("answer = %d %s, want %d %s", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}
	if body := rec.body["POST /tasks/t_1/start"]; body != `{"decision":"reject","reason":"too big"}` {
		t.Errorf("forwarded body = %s", body)
	}
}

func TestTryDecisionRoute(t *testing.T) {
	b, rec := newStubBackend(t)
	handler := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	// The number keeps the digits that the person wrote.
	const exact = `{"decision":{"type":"decision"},"values":{"input.amount":1000.50}}`
	for _, tt := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"decision with an error", `{"decision":{}}`, http.StatusBadRequest, "CONFIG_INVALID"},
		{"unknown field", `{"decision":{},"run":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"body over the limit", `{"decision":"` + strings.Repeat("x", client.MaxTryDecisionBytes) + `"}`, http.StatusBadRequest, "http: request body too large"},
		{"exact number", exact, http.StatusOK, `"path":"big","by":"rules"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/decisions/try", strings.NewReader(tt.body)))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("answer = %d %s, want %d %s", w.Code, w.Body, tt.status, tt.want)
			}
		})
	}
	if body := rec.body["POST /decisions/try"]; body != exact {
		t.Errorf("forwarded body = %s, want %s", body, exact)
	}
}

func TestHandleAndAutonomyRoutes(t *testing.T) {
	b, rec := newStubBackend(t)
	h := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, tt := range []struct {
		name, path, body string
		status           int
		want, wantBody   string
		wantRequest      string
	}{
		{"handle", "/tasks/t_1/handle", `{"note":"fixed by hand"}`, 200, `"accepted":true`, `"note":"fixed by hand"`, "POST /tasks/t_1/handle"},
		{"handle refused", "/tasks/t_open/handle", `{"note":"x"}`, 409, "CONFLICT", "", ""},
		{"handle unknown field", "/tasks/t_1/handle", `{"note":"x","extra":1}`, 400, "INVALID_REQUEST", "", ""},
		{"handle bad body", "/tasks/t_1/handle", `nope`, 400, "INVALID_REQUEST", "", ""},
		{"retry sends the same work", "/tasks/t_1/retry", "", 400, "inputs.issue", `"inputs":{"n":9007199254740993},"key":"retry-t_1"`, "POST /tasks"},
		{"pause with reason", "/autonomy/pause?reason=lunch+%26+more", "", 200, `"paused":true`, "reason=lunch+%26+more", "POST /autonomy/pause"},
		{"pause without reason", "/autonomy/pause", "", 200, `"paused":true`, "", "POST /autonomy/pause"},
		{"resume", "/autonomy/resume", "", 200, `"resumed":true`, "", "POST /autonomy/resume"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.want) {
				t.Fatalf("POST %s = %d %s, want %d %s", tt.path, w.Code, w.Body, tt.status, tt.want)
			}
			if tt.wantRequest == "" {
				return
			}
			if !rec.has(tt.wantRequest) || !strings.Contains(rec.body[tt.wantRequest], tt.wantBody) {
				t.Fatalf("daemon got %v, body %q, want %s with %q", rec.reqs, rec.body[tt.wantRequest], tt.wantRequest, tt.wantBody)
			}
		})
	}
}

func TestPauseAndCancelTree(t *testing.T) {
	b, rec := newStubBackend(t)
	if err := b.PauseHub(t.Context(), "lunch & more"); err != nil {
		t.Fatal(err)
	}
	if got := rec.body["POST /pause"]; got != "reason=lunch+%26+more" {
		t.Fatalf("pause query = %q", got)
	}
	cancelled, err := b.CancelTree(t.Context(), "t_2")
	if err != nil || !slices.Equal(cancelled, []string{"t_2", "t_9"}) {
		t.Fatalf("CancelTree = %v, %v", cancelled, err)
	}
	if _, err := b.CancelTree(t.Context(), ""); err == nil {
		t.Fatal("CancelTree accepted an empty ID")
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

func TestTransportErrorSaysHowToRecover(t *testing.T) {
	dir := shortDir(t) // nothing listens here
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{Code: "DAEMON_START_FAILED", Message: "no start", Command: "goworker serve", Log: "daemon.log"})
	_, err := b.Snapshot(t.Context())
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Code != "DAEMON_START_FAILED" || apiErr.status != http.StatusServiceUnavailable {
		t.Fatalf("snapshot error = %#v", err)
	}
	if apiErr.Command != "goworker serve" || apiErr.Log != "daemon.log" {
		t.Fatalf("error %#v lacks the command or the log", apiErr)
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
	return NewAssetHandler(application.AssetFileServerFS(os.DirFS("../../frontend")), data, Native{})
}

func TestConfigBackend(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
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
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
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
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 400, map[string]string{"code": "NO_ACTIVE_CONFIG", "message": "no configuration"})
	})
	mux.HandleFunc("POST /config", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 409, map[string]string{"code": "AUTHORITY_CONFIRMATION", "message": "authority changed in profile agent"})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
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
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 404, map[string]string{"code": "NOT_FOUND", "message": "not found"})
	})
	dir := stubDaemon(t, mux)
	b := NewClientBackend(client.New(client.SocketPath(dir)), daemon.Outage{})
	v, err := b.Config(t.Context())
	if err != nil || v.Revision != "" || v.Config != nil {
		t.Fatalf("view: %+v %v", v, err)
	}
}

func TestRequestChangesValidationAndHappyPath(t *testing.T) {
	rec := &recorder{}
	mux := stubMux(rec)
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	b := NewClientBackend(daemonClient, daemon.Outage{})

	for name, tt := range map[string]struct {
		hash     string
		feedback string
		wantCode string
	}{
		"empty feedback":      {hash: "fullhash", feedback: "   \n\t ", wantCode: "FEEDBACK_REQUIRED"},
		"too long feedback":   {hash: "fullhash", feedback: strings.Repeat("x", maxFeedbackLength+1), wantCode: "FEEDBACK_REQUIRED"},
		"missing subjecthash": {hash: "", feedback: "please fix", wantCode: "INVALID_REQUEST"},
	} {
		err := b.RequestChanges(t.Context(), "a_1", tt.hash, tt.feedback)
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != tt.wantCode || apiErr.status != http.StatusBadRequest {
			t.Errorf("%s: got %#v, want code %s", name, err, tt.wantCode)
		}
	}
	if rec.has("POST /approvals/a_1") {
		t.Fatal("invalid request_changes reached the daemon")
	}

	if err := b.RequestChanges(t.Context(), "a_1", "fullhash", "  fix the error handling  "); err != nil {
		t.Fatalf("happy path error: %v", err)
	}
	var got client.DecisionRequest
	if err := json.Unmarshal([]byte(rec.body["POST /approvals/a_1"]), &got); err != nil {
		t.Fatal(err)
	}
	if got.Decision != client.DecisionRequestChanges || got.Hash != "fullhash" || got.Feedback != "fix the error handling" {
		t.Fatalf("decision body = %+v", got)
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/approvals/a_1/request-changes", strings.NewReader(`{"hash":"fullhash","feedback":"update test"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatalf("route response = %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/approvals/a_1/request-changes", strings.NewReader(`{"hash":"fullhash","feedback":"   "}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "FEEDBACK_REQUIRED") {
		t.Fatalf("route empty feedback = %d %s", w.Code, w.Body)
	}
}

func TestRecoveryRecoverAndResumeForce(t *testing.T) {
	rec := &recorder{}
	mux := http.NewServeMux()
	hasChanges := true
	mux.HandleFunc("GET /tasks/{id}/recovery", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") == "t_missing" {
			reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "task not found"})
			return
		}
		reply(w, http.StatusOK, client.Recovery{
			Workspace:    "/tmp/ws",
			HasChanges:   &hasChanges,
			ProcessGroup: "dead",
			Actions:      []string{"discard", "keep", "retry"},
		})
	})
	mux.HandleFunc("POST /tasks/{id}/recovery/{action}", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") == "t_conflict" {
			reply(w, http.StatusConflict, client.ErrorResponse{Code: "CONFLICT", Message: "not interrupted"})
			return
		}
		action := r.PathValue("action")
		res := client.RecoveryResult{Accepted: true}
		switch action {
		case "keep":
			res.Branch = "goworker/t_1"
			res.Commit = "abc123"
		case "retry":
			res.TaskID = "t_retry"
		}
		reply(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, r.URL.RawQuery)
		reply(w, http.StatusOK, client.ResumeResult{Resumed: true})
	})

	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	b := NewClientBackend(daemonClient, daemon.Outage{})

	info, err := b.Recovery(t.Context(), "t_1")
	if err != nil {
		t.Fatal(err)
	}
	if info.HasChanges == nil || !*info.HasChanges || len(info.Actions) != 3 {
		t.Fatalf("recovery = %+v", info)
	}

	if _, err := b.Recovery(t.Context(), "t_missing"); err == nil {
		t.Fatal("expected NOT_FOUND for missing task")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" || apiErr.status != http.StatusNotFound {
			t.Fatalf("missing recovery error = %#v", err)
		}
	}

	for _, action := range []string{"discard", "keep", "retry"} {
		res, err := b.Recover(t.Context(), "t_1", action)
		if err != nil || !res.Accepted {
			t.Fatalf("recover %s = %+v, %v", action, res, err)
		}
		if action == "keep" && res.Branch != "goworker/t_1" {
			t.Fatalf("keep result = %+v", res)
		}
		if action == "retry" && res.TaskID != "t_retry" {
			t.Fatalf("retry result = %+v", res)
		}
	}

	if _, err := b.Recover(t.Context(), "t_1", "explode"); err == nil {
		t.Fatal("expected error for invalid recovery action")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "INVALID_REQUEST" {
			t.Fatalf("invalid action error = %#v", err)
		}
	}

	if _, err := b.Recover(t.Context(), "t_conflict", "discard"); err == nil {
		t.Fatal("expected CONFLICT for non-interrupted task")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "CONFLICT" || apiErr.status != http.StatusConflict {
			t.Fatalf("conflict error = %#v", err)
		}
	}

	if err := b.ResumeForce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec.body["POST /resume"] != "force=true" {
		t.Fatalf("resume query = %q, want force=true", rec.body["POST /resume"])
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t_1/recovery", http.NoBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"process_group":"dead"`) {
		t.Fatalf("GET recovery route = %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/t_1/recovery/retry", http.NoBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"task_id":"t_retry"`) {
		t.Fatalf("POST recovery route = %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/resume?force=true", http.NoBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"resumed":true`) {
		t.Fatalf("POST resume force route = %d %s", w.Code, w.Body)
	}
}

func TestUsageMappingIncludingNulls(t *testing.T) {
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tokensIn := int64(1200)
	tokensOut := int64(300)
	cost := int64(5000)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("days") == "1" {
			reply(w, http.StatusOK, json.RawMessage(`{"days":1,"attempts":[],"totals":[]}`))
			return
		}
		days := 7
		if r.URL.Query().Get("days") == "14" {
			days = 14
		}
		reply(w, http.StatusOK, client.UsageReport{
			Days: days,
			Attempts: []client.UsageAttempt{
				{
					TaskID:       "t_1",
					Attempt:      1,
					Profile:      "default",
					Provider:     "fake",
					StartedAt:    at,
					DurationMS:   450,
					TokensIn:     &tokensIn,
					TokensOut:    &tokensOut,
					CostMicroUSD: &cost,
				},
				{
					TaskID:     "t_2",
					Attempt:    1,
					Profile:    "default",
					Provider:   "fake",
					StartedAt:  at,
					DurationMS: 200,
				},
			},
			Totals: []client.UsageTotal{
				{
					Day:                 "2026-12-20",
					Profile:             "default",
					Provider:            "fake",
					Attempts:            2,
					UnknownAttempts:     1,
					UnknownCostAttempts: 1,
					TokensIn:            1200,
					TokensOut:           300,
					CostMicroUSD:        5000,
				},
			},
			Models: []client.UsageModel{{Day: "2026-12-20", Provider: "fake", Members: []string{"ada"}, Attempts: 2, UnknownAttempts: 1, TokensIn: 1200, TokensOut: 300}},
		})
	})

	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	b := NewClientBackend(daemonClient, daemon.Outage{})

	report, err := b.Usage(t.Context(), 14)
	if err != nil {
		t.Fatal(err)
	}
	if report.Days != 14 || len(report.Attempts) != 2 {
		t.Fatalf("report = %+v", report)
	}
	if report.Attempts[0].TokensIn == nil || *report.Attempts[0].TokensIn != 1200 {
		t.Fatalf("known tokens = %+v", report.Attempts[0])
	}
	if report.Attempts[1].TokensIn != nil || report.Attempts[1].TokensOut != nil || report.Attempts[1].CostMicroUSD != nil {
		t.Fatalf("unknown tokens should stay nil: %+v", report.Attempts[1])
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage?days=7", http.NoBody))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /usage = %d %s", w.Code, w.Body)
	}
	var raw struct {
		Attempts []map[string]any    `json:"attempts"`
		Models   []client.UsageModel `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Attempts[1]["tokens_in"] != nil || raw.Attempts[1]["tokens_out"] != nil || raw.Attempts[1]["cost_micro_usd"] != nil {
		t.Fatalf("expected null unknown fields in JSON: %+v", raw.Attempts[1])
	}
	if len(raw.Models) != 1 || raw.Models[0].Model != "" || raw.Models[0].TokensIn != 1200 || raw.Models[0].UnknownAttempts != 1 {
		t.Fatalf("model usage = %+v", raw.Models)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage?days=1", http.NoBody))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"models":null`) {
		t.Fatalf("older daemon GET /usage = %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage?days=999", http.NoBody))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("invalid days = %d %s", w.Code, w.Body)
	}
}

func TestLimitsRouteForwardsRefresh(t *testing.T) {
	b, rec := newStubBackend(t)
	h := NewAssetHandler(http.NotFoundHandler(), b, Native{})
	for _, query := range []string{"", "refresh=1"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/limits?"+query, http.NoBody))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"used_percent":26.5`) {
			t.Fatalf("GET /limits?%s = %d %s", query, w.Code, w.Body)
		}
		rec.mu.Lock()
		got := rec.body["GET /limits"]
		rec.mu.Unlock()
		if got != query {
			t.Errorf("query = %q, want %q", got, query)
		}
	}
}

func TestProvidersRouteMapsQuotaState(t *testing.T) {
	checked := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	renews := checked.Add(2 * time.Hour)
	version := "1.2.3"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /providers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("refresh") != "" {
			t.Errorf("the desktop must not force a provider probe: %s", r.URL.RawQuery)
		}
		reply(w, http.StatusOK, client.ProviderReport{CheckedAt: checked, Providers: []client.Provider{
			{ID: "codex", Installed: true, Version: &version, Auth: "ok", Quota: client.ProviderQuota{State: "available"}},
			{ID: "claude", Installed: true, Auth: "ok", Quota: client.ProviderQuota{State: "exhausted", ExhaustedAt: &checked, RenewsAt: &renews, Reason: "limit"}},
		}})
	})
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	h := newTestHandler(t, NewClientBackend(daemonClient, daemon.Outage{}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/providers", http.NoBody))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /providers = %d %s", w.Code, w.Body)
	}
	var got client.ProviderReport
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) != 2 || got.Providers[1].Quota.State != "exhausted" || got.Providers[1].Quota.RenewsAt == nil || !got.Providers[1].Quota.RenewsAt.Equal(renews) || got.Providers[0].Quota.RenewsAt != nil {
		t.Fatalf("providers = %+v", got)
	}
}

func TestMapAuthorityChanges(t *testing.T) {
	b := &ClientBackend{}
	err := b.mapError(&client.APIError{StatusCode: 409, Code: "AUTHORITY_CONFIRMATION", Changes: []string{"profile/a"}})
	var got *apiError
	if !errors.As(err, &got) || len(got.Changes) != 1 || got.Changes[0] != "profile/a" {
		t.Fatalf("mapped error = %v, want authority changes [profile/a]", err)
	}
}

func TestTaskDetailCarriesStepsAndResumeAt(t *testing.T) {
	resumeAt := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	inTokens, outTokens := int64(2400), int64(610)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "t_missing" {
			reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "task not found"})
			return
		}
		reply(w, http.StatusOK, client.Task{
			ID:       r.PathValue("id"),
			Status:   client.TaskPaused,
			Inputs:   json.RawMessage(`{}`),
			Reason:   "codex: usage limit reached",
			ResumeAt: &resumeAt,
			Steps: []client.TaskStep{
				{Step: 0, StepID: "implement", Profile: "dev", Provider: "codex", DurationMS: 3500, TokensIn: &inTokens, TokensOut: &outTokens},
			},
		})
	})
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	b := NewClientBackend(daemonClient, daemon.Outage{})

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t_1", http.NoBody))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /tasks/t_1 = %d %s", w.Code, w.Body)
	}
	var got task
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ResumeAt == nil || !got.ResumeAt.Equal(resumeAt) || len(got.Steps) != 1 ||
		got.Steps[0].StepID != "implement" || got.Steps[0].TokensIn == nil || *got.Steps[0].TokensIn != 2400 {
		t.Fatalf("got task = %+v", got)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t_missing", http.NoBody))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "NOT_FOUND") {
		t.Fatalf("missing task = %d %s", w.Code, w.Body)
	}
}

func TestTaskEventsAndInboxRoutes(t *testing.T) {
	mux := stubMux(&recorder{})
	mux.HandleFunc("GET /inbox", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, client.Inbox{Items: []client.InboxItem{
			{Kind: client.InboxFailure, TaskID: "t_3", Status: client.TaskFailed, Reason: "boom", NextActions: []string{"goworker resubmit t_3"}},
		}})
	})
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	h := newTestHandler(t, NewClientBackend(daemonClient, daemon.Outage{}))
	tests := []struct {
		name, path, want string
	}{
		{"task events", "/tasks/t_7/events", `"for":"t_7"`},
		{"inbox", "/inbox", `"next_actions":["goworker resubmit t_3"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, http.NoBody))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tt.want) {
				t.Fatalf("GET %s = %d %s, want %s", tt.path, w.Code, w.Body, tt.want)
			}
		})
	}
}

func TestSnapshotKeepsTheDaemonsSupersededFlags(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, client.TaskPage{Tasks: []client.Task{
			{ID: "t_1", Seq: 1, Status: client.TaskFailed, Workflow: "w", Project: "p", Superseded: true},
			{ID: "t_2", Seq: 2, Status: client.TaskQueued, Workflow: "w", Project: "p"},
		}})
	})
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, client.ApprovalList{}) })
	mux.HandleFunc("GET /hub", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, client.HubStatus{}) })
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	snap, err := NewClientBackend(daemonClient, daemon.Outage{}).Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Tasks[0].Superseded || snap.Tasks[1].Superseded {
		t.Fatalf("superseded flags = %v %v, want true false", snap.Tasks[0].Superseded, snap.Tasks[1].Superseded)
	}
}

func TestOlderTasksAsksTheDaemonForTheNextPage(t *testing.T) {
	var query string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		reply(w, http.StatusOK, client.TaskPage{Tasks: []client.Task{{ID: "t_1", Seq: 1, Status: client.TaskSucceeded}}, Next: "t_1"})
	})
	dir := stubDaemon(t, mux)
	daemonClient := client.New(client.SocketPath(dir))
	t.Cleanup(daemonClient.CloseIdleConnections)
	page, err := NewClientBackend(daemonClient, daemon.Outage{}).OlderTasks(t.Context(), "t_9")
	if err != nil {
		t.Fatal(err)
	}
	if query != "before=t_9" || len(page.Tasks) != 1 || page.Tasks[0].ID != "t_1" || page.Next != "t_1" {
		t.Fatalf("query %q, page %+v", query, page)
	}
}
