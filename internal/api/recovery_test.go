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

func TestRecoveryRoutes(t *testing.T) {
	db := openFeedStore(t)
	ctx := t.Context()
	rev, err := db.Publish(ctx, "none", []byte(`{}`), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"issue":"x"}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/tasks/"+task.ID+"/recovery", http.NoBody))
	view := decodeFeedJSON[client.Recovery](t, get)
	if view.ProcessGroup != "unknown" || len(view.Actions) != 3 || len(view.Events) == 0 {
		t.Fatalf("view = %+v", view)
	}
	conflict := httptest.NewRecorder()
	handler.ServeHTTP(conflict, operatorRequest(http.MethodPost, "/resume", nil))
	if conflict.Code != http.StatusConflict {
		t.Fatalf("resume = %d: %s", conflict.Code, conflict.Body)
	}
	retry := httptest.NewRecorder()
	handler.ServeHTTP(retry, operatorRequest(http.MethodPost, "/tasks/"+task.ID+"/recovery/retry", nil))
	result := decodeFeedJSON[client.RecoveryResult](t, retry)
	if !result.Accepted || result.TaskID == "" {
		t.Fatalf("retry = %+v", result)
	}
	nonInterrupted := httptest.NewRecorder()
	handler.ServeHTTP(nonInterrupted, operatorRequest(http.MethodPost, "/tasks/"+result.TaskID+"/recovery/discard", nil))
	if nonInterrupted.Code != http.StatusConflict {
		t.Fatalf("non-interrupted action = %d", nonInterrupted.Code)
	}
	resumed := httptest.NewRecorder()
	handler.ServeHTTP(resumed, operatorRequest(http.MethodPost, "/resume", nil))
	if !decodeFeedJSON[client.ResumeResult](t, resumed).Resumed {
		t.Fatal("resume rejected")
	}
}
