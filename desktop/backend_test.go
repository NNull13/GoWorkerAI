package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestFixtureRepresentsOneOccupiedWorkerSlot(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	view, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if view.Mode != "fixture" || view.Hub.Paused || view.Hub.Revision == "" {
		t.Fatalf("unexpected fixture hub state: mode %q, hub %+v", view.Mode, view.Hub)
	}
	if len(view.Approvals) != 1 || len(view.Tasks) == 0 {
		t.Fatalf("fixture has %d approvals and %d tasks", len(view.Approvals), len(view.Tasks))
	}
	ap := view.Approvals[0]
	if ap.State != "pending" || !ap.Expires.After(view.At) {
		t.Fatalf("approval must be pending at capture time: %+v", ap)
	}
	subject, err := json.Marshal(ap.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(subject)); ap.Hash != got {
		t.Fatalf("approval hash = %q, want %q", ap.Hash, got)
	}

	var previousTaskSeq int64
	var active, queued int
	for _, task := range view.Tasks {
		if task.Seq <= previousTaskSeq {
			t.Fatalf("task %s is out of FIFO order", task.ID)
		}
		previousTaskSeq = task.Seq
		events := view.Events[task.ID]
		if len(events) == 0 {
			t.Fatalf("task %s has no events", task.ID)
		}
		var previousEventSeq int64
		for _, event := range events {
			if event.Seq <= previousEventSeq || event.At.After(view.At) {
				t.Fatalf("task %s has an out-of-order event: %+v", task.ID, event)
			}
			previousEventSeq = event.Seq
		}
		latest := events[len(events)-1]
		if latest.Kind != task.Status {
			t.Fatalf("task %s ends with %q but has status %q", task.ID, latest.Kind, task.Status)
		}
		switch task.Status {
		case "queued":
			queued++
		case "running", "cancelling", "ready", "awaiting_approval":
			active++
			if task.Status != "awaiting_approval" || task.ID != ap.TaskID || task.Step != ap.Step || task.AttemptID != "" {
				t.Fatalf("approval does not match the gated task: approval %s, task %+v", ap.ID, task)
			}
			var fields map[string]string
			if err := json.Unmarshal(latest.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["approval_id"] != ap.ID || fields["subject_hash"] != ap.Hash || fields["attempt_id"] != ap.AttemptID {
				t.Fatalf("gate event does not match approval %s: %s", ap.ID, latest.Data)
			}
		}
	}
	if active != 1 || queued != 2 {
		t.Fatalf("fixture has %d active and %d queued tasks, want one active and two queued", active, queued)
	}
}

func TestFixtureAssetHandler(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler(t, fixture)
	t.Run("Wails serves the frontend", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Fixture mode") {
			t.Fatalf("frontend response status %d, body %q", response.Code, response.Body.String())
		}
	})
	t.Run("snapshot is readable", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/snapshot.json", nil))
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("snapshot response status %d, headers %v", response.Code, response.Header())
		}
		var got snapshot
		if err := json.NewDecoder(response.Body).Decode(&got); err != nil || got.Mode != "fixture" {
			t.Fatalf("snapshot mode %q, error %v", got.Mode, err)
		}
	})
	t.Run("snapshot rejects writes", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/snapshot.json", nil))
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("snapshot write response status %d, headers %v", response.Code, response.Header())
		}
	})
	t.Run("snapshot honors cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/snapshot.json", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("cancelled snapshot response status %d", response.Code)
		}
	})
}

func TestFixtureApproveAndErrors(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler(t, fixture)
	view, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ap := view.Approvals[0]

	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, `{"approve":false,"hash":"`+ap.Hash+`","reason":"  "}`),
		http.StatusBadRequest, "REASON_REQUIRED")
	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, `{"approve":true,"hash":"wrong-hash"}`),
		http.StatusConflict, "EVIDENCE_CHANGED")
	assertAPIError(t, postJSON(handler, "/approvals/ap_missing", `{"approve":true,"hash":"`+ap.Hash+`"}`),
		http.StatusNotFound, "NOT_FOUND")
	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, `{"approve":true,"hash":"`+ap.Hash+`","extra":1}`),
		http.StatusBadRequest, "INVALID_REQUEST")
	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, `{}{}`),
		http.StatusBadRequest, "INVALID_REQUEST")
	oversized := `{"approve":true,"hash":"` + strings.Repeat("a", 33<<10) + `"}`
	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, oversized),
		http.StatusBadRequest, "INVALID_REQUEST")

	resp := postJSON(handler, "/approvals/"+ap.ID, `{"approve":true,"hash":"`+ap.Hash+`","reason":"looks good"}`)
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"accepted":true`) {
		t.Fatalf("approve response = %d %s", resp.Code, resp.Body.String())
	}
	assertAPIError(t, postJSON(handler, "/approvals/"+ap.ID, `{"approve":true,"hash":"`+ap.Hash+`"}`),
		http.StatusConflict, "CONFLICT")

	after, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.Approvals[0].State != "approved" {
		t.Fatalf("approval state = %q, want approved", after.Approvals[0].State)
	}
	task := findTaskByID(t, after, ap.TaskID)
	if task.Status != "ready" || task.Step != ap.Step+1 {
		t.Fatalf("task after approve = %+v", task)
	}
	events := after.Events[ap.TaskID]
	if events[len(events)-1].Kind != "approval_approved" {
		t.Fatalf("last event = %+v, want approval_approved", events[len(events)-1])
	}
}

func TestFixtureRejectCancelAndResume(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler(t, fixture)
	view, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ap := view.Approvals[0]

	resp := postJSON(handler, "/approvals/"+ap.ID, `{"approve":false,"hash":"`+ap.Hash+`","reason":"needs tests"}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("reject response = %d %s", resp.Code, resp.Body.String())
	}
	after, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task := findTaskByID(t, after, ap.TaskID)
	if task.Status != "failed" || task.Reason != "needs tests" || after.Approvals[0].State != "rejected" {
		t.Fatalf("state after reject: task=%+v approval=%+v", task, after.Approvals[0])
	}

	var queuedID, terminalID string
	for _, item := range after.Tasks {
		if item.Status == "queued" && queuedID == "" {
			queuedID = item.ID
		}
		if item.Status == "succeeded" && terminalID == "" {
			terminalID = item.ID
		}
	}
	resp = postJSON(handler, "/tasks/"+queuedID+"/cancel", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("cancel queued response = %d %s", resp.Code, resp.Body.String())
	}
	assertAPIError(t, postJSON(handler, "/tasks/"+terminalID+"/cancel", ""), http.StatusConflict, "CONFLICT")
	assertAPIError(t, postJSON(handler, "/tasks/t_missing/cancel", ""), http.StatusNotFound, "NOT_FOUND")

	fixture.mu.Lock()
	fixture.data.Hub.Paused = true
	fixture.mu.Unlock()
	resp = postJSON(handler, "/resume", "")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"resumed":true`) {
		t.Fatalf("resume response = %d %s", resp.Code, resp.Body.String())
	}
	resumed, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Hub.Paused {
		t.Fatal("hub remained paused after resume")
	}
	if got := findTaskByID(t, resumed, queuedID); got.Status != "cancelled" {
		t.Fatalf("queued task after cancel = %+v", got)
	}
}

func TestFixtureCancelAwaitingApprovalAndConcurrency(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	view, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ap := view.Approvals[0]

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = fixture.Snapshot(t.Context())
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := fixture.CancelTask(t.Context(), ap.TaskID); err != nil {
			t.Errorf("cancel awaiting task: %v", err)
		}
	}()
	wg.Wait()

	after, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := findTaskByID(t, after, ap.TaskID); got.Status != "cancelled" {
		t.Fatalf("awaiting task after cancel = %+v", got)
	}
	if after.Approvals[0].State != "cancelled" {
		t.Fatalf("approval after task cancel = %+v", after.Approvals[0])
	}
}

func TestFixtureCancelRunningAndReady(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler(t, fixture)

	fixture.mu.Lock()
	var runningID, readyID string
	for i := range fixture.data.Tasks {
		if fixture.data.Tasks[i].Status == "queued" {
			if runningID == "" {
				fixture.data.Tasks[i].Status = "running"
				fixture.data.Tasks[i].AttemptID = "att-running"
				runningID = fixture.data.Tasks[i].ID
			} else if readyID == "" {
				fixture.data.Tasks[i].Status = "ready"
				readyID = fixture.data.Tasks[i].ID
			}
		}
	}
	fixture.mu.Unlock()

	if resp := postJSON(handler, "/tasks/"+runningID+"/cancel", ""); resp.Code != http.StatusOK {
		t.Fatalf("cancel running response = %d %s", resp.Code, resp.Body.String())
	}
	if resp := postJSON(handler, "/tasks/"+readyID+"/cancel", ""); resp.Code != http.StatusOK {
		t.Fatalf("cancel ready response = %d %s", resp.Code, resp.Body.String())
	}
	after, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := findTaskByID(t, after, runningID); got.Status != "cancelling" {
		t.Fatalf("running task after cancel = %+v", got)
	}
	if got := findTaskByID(t, after, readyID); got.Status != "cancelled" {
		t.Fatalf("ready task after cancel = %+v", got)
	}
}

func newTestHandler(t *testing.T, data backend) http.Handler {
	t.Helper()
	assets, err := fs.Sub(frontend, "frontend")
	if err != nil {
		t.Fatal(err)
	}
	return newAssetHandler(application.AssetFileServerFS(assets), data)
}

func postJSON(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertAPIError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, wantStatus, rec.Body.String())
	}
	var got apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if got.Code != wantCode || got.Message == "" {
		t.Fatalf("api error = %+v, want code %q", got, wantCode)
	}
}

func findTaskByID(t *testing.T, view snapshot, id string) task {
	t.Helper()
	for _, item := range view.Tasks {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("task %s not found in snapshot", id)
	return task{}
}
