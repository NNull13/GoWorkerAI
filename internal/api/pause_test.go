package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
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

// TestHeldProjectIsShown checks that GET /hub, the inbox and a resume name
// the project an interrupted task holds and the commands that release it.
func TestHeldProjectIsShown(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	ctx := t.Context()
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "test", Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Interrupt(ctx, task.ID, task.AttemptID, "deliver: name already taken", tasks.Delivery{}, storage.HoldProject); err != nil {
		t.Fatal(err)
	}
	// Handling records a note but does not reconcile, so the item stays.
	if err := db.Handle(ctx, task.ID, "seen"); err != nil {
		t.Fatal(err)
	}
	want := []client.HeldProject{{Project: "repo", Tasks: []string{task.ID}, NextActions: []string{
		"goworker recover show " + task.ID, "goworker recover retry " + task.ID,
		"goworker recover keep " + task.ID, "goworker recover discard " + task.ID,
	}}}
	sameHeld := func(a, b client.HeldProject) bool {
		return a.Project == b.Project && slices.Equal(a.Tasks, b.Tasks) && slices.Equal(a.NextActions, b.NextActions)
	}
	if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); status.Paused || !slices.EqualFunc(status.Held, want, sameHeld) {
		t.Fatalf("hub status = %+v", status)
	}
	inbox := getFeedJSON[client.Inbox](t, handler, "/inbox")
	if len(inbox.Items) != 1 || inbox.Items[0].TaskID != task.ID || inbox.Items[0].Holds != "repo" ||
		!slices.Equal(inbox.Items[0].NextActions, want[0].NextActions) {
		t.Fatalf("inbox = %+v", inbox)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, operatorRequest(http.MethodPost, "/resume", nil))
	if result := decodeFeedJSON[client.ResumeResult](t, response); !result.Resumed || !slices.EqualFunc(result.Held, want, sameHeld) {
		t.Fatalf("resume response = %s", response.Body)
	}
}
