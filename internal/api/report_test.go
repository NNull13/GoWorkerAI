package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

func TestReportRoute(t *testing.T) {
	ctx := t.Context()
	db := openFeedStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo",
		Signature: "0000000000000000000000000000000000000000000000000000000000000000",
		Inputs:    json.RawMessage(`{"summary":"hello","board_id":"B-1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	report := getFeedJSON[client.TaskReport](t, handler, "/tasks/"+task.ID+"/report")
	if report.Task.ID != task.ID || report.Task.Summary != "hello" || report.Task.BoardID != "B-1" || report.Task.Status != client.TaskQueued ||
		report.Totals.Tasks != 1 || report.Steps == nil || report.Checks == nil || report.Approvals == nil {
		t.Fatalf("report = %+v", report)
	}
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/tasks/t_9999/report", http.NoBody))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing task = %d: %s", missing.Code, missing.Body.String())
	}
}
