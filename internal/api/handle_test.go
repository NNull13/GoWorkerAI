package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func postJSON(handler http.Handler, path, body string, bearer bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if bearer {
		r.Header.Set("Authorization", "Bearer token")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestHandleEndpointMarksFailedTasksHandled(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	submit := func() tasks.Task {
		task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	failed := submit()
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	queued := submit()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db)

	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"ok"}`, true); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "FORBIDDEN_AGENT") {
		t.Fatalf("agent token: %d %s", w.Code, w.Body.String())
	}
	for name, tc := range map[string]struct {
		path, body, code string
		status           int
	}{
		"blank note":   {"/tasks/" + failed.ID + "/handle", `{"note":"  "}`, "NOTE_INVALID", http.StatusBadRequest},
		"missing note": {"/tasks/" + failed.ID + "/handle", `{}`, "NOTE_INVALID", http.StatusBadRequest},
		"long note":    {"/tasks/" + failed.ID + "/handle", `{"note":"` + strings.Repeat("x", 501) + `"}`, "NOTE_INVALID", http.StatusBadRequest},
		"unknown":      {"/tasks/" + failed.ID + "/handle", `{"note":"x","extra":1}`, "INVALID_REQUEST", http.StatusBadRequest},
		"open task":    {"/tasks/" + queued.ID + "/handle", `{"note":"x"}`, "CONFLICT", http.StatusConflict},
		"missing task": {"/tasks/t_9999/handle", `{"note":"x"}`, "NOT_FOUND", http.StatusNotFound},
	} {
		w := postJSON(handler, tc.path, tc.body, false)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if got, _ := db.Get(ctx, failed.ID); got.Handled() {
		t.Fatalf("rejected requests handled the task: %+v", got)
	}

	w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":" fixed by hand "}`, false)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"accepted":true}` {
		t.Fatalf("handle: %d %s", w.Code, w.Body.String())
	}
	list := httptest.NewRecorder()
	handler.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	var got []client.Task
	if err := json.Unmarshal(list.Body.Bytes(), &got); err != nil || len(got) != 2 {
		t.Fatalf("list: %v %s", err, list.Body.String())
	}
	if !got[0].Handled || got[0].HandledAt == nil || got[0].HandledNote != "fixed by hand" || got[1].Handled {
		t.Fatalf("handled fields: %+v", got)
	}
	events, err := db.Events(ctx, failed.ID, tasks.TaskHandled)
	if err != nil || len(events) != 1 || string(events[0].Data) != `{"note":"fixed by hand"}` {
		t.Fatalf("events: %+v %v", events, err)
	}
	// The length rule counts the submitted bytes, before trimming.
	edge := strings.Repeat("x", 500)
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+edge+`"}`, false); w.Code != http.StatusOK {
		t.Fatalf("boundary note: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+edge+` "}`, false); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "NOTE_INVALID") {
		t.Fatalf("trailing whitespace past 500 bytes: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+strings.Repeat("é", 250)+`"}`, false); w.Code != http.StatusOK {
		t.Fatalf("500 multibyte bytes: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+strings.Repeat("é", 251)+`"}`, false); w.Code != http.StatusBadRequest {
		t.Fatalf("502 multibyte bytes: %d %s", w.Code, w.Body.String())
	}
}

func TestRejectedApprovalIsReportedAsRejected(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db)
	w := postJSON(handler, "/approvals/ap_0001", `{"decision":"reject","hash":"`+hash+`","reason":"no"}`, false)
	if w.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/tasks/"+claimed.ID, nil))
	var task client.Task
	if err := json.Unmarshal(r.Body.Bytes(), &task); err != nil || task.Status != client.TaskRejected || task.Reason != "no" {
		t.Fatalf("task: %v %s", err, r.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+claimed.ID+"/handle", `{"note":"x"}`, false); w.Code != http.StatusConflict {
		t.Fatalf("handling a rejected task: %d %s", w.Code, w.Body.String())
	}
}
