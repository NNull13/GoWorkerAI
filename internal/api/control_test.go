package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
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
	if got := post("/pause?reason=" + strings.Repeat("x", autonomy.MaxPauseReasonBytes+1)); got.Code != http.StatusBadRequest {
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

func TestAutonomyRoutesReportInTheHubAndTheInbox(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	post := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, nil))
		return response
	}
	for _, tt := range []struct {
		path       string
		wantPaused bool
		wantReason string
	}{
		{"/autonomy/pause?reason=incident", true, "incident"},
		{"/autonomy/pause?reason=again", true, "incident"},
		{"/autonomy/resume", false, ""},
	} {
		if got := decodeFeedJSON[client.AutonomyResult](t, post(tt.path)); got.Paused != tt.wantPaused {
			t.Fatalf("%s = %+v", tt.path, got)
		}
		status := getFeedJSON[client.HubStatus](t, handler, "/hub")
		items := getFeedJSON[client.Inbox](t, handler, "/inbox").Items
		if !tt.wantPaused {
			if status.AutonomyPaused != nil || len(items) != 0 {
				t.Fatalf("%s: status = %+v, inbox = %+v", tt.path, status, items)
			}
			continue
		}
		if a := status.AutonomyPaused; a == nil || a.By != "operator" || a.Why != "incident" || status.Paused {
			t.Fatalf("%s: status = %+v", tt.path, status)
		}
		if len(items) != 1 || items[0].Kind != client.InboxAutonomyPaused || items[0].Reason != tt.wantReason {
			t.Fatalf("%s: inbox = %+v", tt.path, items)
		}
	}
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/autonomy/pause", http.NoBody))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("pause without the operator token = %d", anonymous.Code)
	}
}

func TestStartApprovalRoutes(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, strings.NewReader(body)))
		return response
	}
	for _, on := range []bool{true, false} {
		body := `{"on":false}`
		if on {
			body = `{"on":true}`
		}
		if got := decodeFeedJSON[client.StartApproval](t, post("/start-approval", body)); got.On != on {
			t.Fatalf("answer = %+v, want on = %v", got, on)
		}
		if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); status.StartApproval != on {
			t.Fatalf("hub = %+v, want start approval %v", status, on)
		}
	}
	for _, tt := range []struct {
		path, body string
		want       int
	}{
		{"/start-approval", `{"on":"yes"}`, http.StatusBadRequest},
		{"/tasks/t_9999/start", `{"decision":"approve"}`, http.StatusNotFound},
		{"/tasks/t_9999/start", `{"decision":"later"}`, http.StatusBadRequest},
	} {
		if response := post(tt.path, tt.body); response.Code != tt.want {
			t.Errorf("%s %s = %d %s, want %d", tt.path, tt.body, response.Code, response.Body, tt.want)
		}
	}
}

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
	handler.ServeHTTP(get, operatorRequest(http.MethodGet, "/tasks/"+task.ID+"/recovery", nil))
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
