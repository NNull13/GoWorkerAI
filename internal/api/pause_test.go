package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestPauseAndResumeRoutes(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	post := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, nil))
		return response
	}
	if got := post("/pause?reason=" + url.QueryEscape("deploy freeze")); !decodeFeedJSON[client.PauseResult](t, got).Paused {
		t.Fatalf("pause response = %s", got.Body)
	}
	status := getFeedJSON[client.HubStatus](t, handler, "/hub")
	if !status.Paused || status.PausedBy != "operator" || status.PausedWhy != "deploy freeze" {
		t.Fatalf("status while paused = %+v", status)
	}
	if got := post("/pause?reason=" + strings.Repeat("x", hub.MaxPauseReasonBytes+1)); got.Code != http.StatusBadRequest {
		t.Fatalf("long reason = %d, want 400", got.Code)
	}
	if got := post("/resume"); !decodeFeedJSON[client.ResumeResult](t, got).Resumed {
		t.Fatalf("resume response = %s", got.Body)
	}
	if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); status.Paused || status.PausedBy != "" {
		t.Fatalf("status after resume = %+v", status)
	}

	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/pause", http.NoBody))
	if anonymous.Code != http.StatusUnauthorized && anonymous.Code != http.StatusForbidden {
		t.Fatalf("pause without the operator credential = %d", anonymous.Code)
	}
}

func TestCancelTreeRoute(t *testing.T) {
	db := openFeedStore(t)
	h := hub.New(hub.Deps{Store: db})
	handler := NewHandler(h, db, testOperatorToken)
	ctx := t.Context()
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	root, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "test", Signature: testSignature, Key: "root"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "test", Signature: testSignature, Key: "child", ParentTaskID: root.ID})
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, nil))
		return response
	}
	if got := post("/tasks/" + root.ID + "/cancel?tree=yes"); got.Code != http.StatusBadRequest {
		t.Fatalf("bad tree value = %d, want 400", got.Code)
	}
	result := decodeFeedJSON[client.Acceptance](t, post("/tasks/"+root.ID+"/cancel?tree=true"))
	if !result.Accepted || !slices.Equal(result.Cancelled, []string{root.ID, child.ID}) {
		t.Fatalf("result = %+v", result)
	}
	for _, id := range []string{root.ID, child.ID} {
		if got, err := db.Get(ctx, id); err != nil || got.Status != tasks.Cancelled {
			t.Fatalf("task %s = %+v, %v", id, got, err)
		}
	}
	if got := post("/tasks/" + root.ID + "/cancel"); got.Code != http.StatusConflict {
		t.Fatalf("plain cancel of a cancelled task = %d, want 409", got.Code)
	}
}
