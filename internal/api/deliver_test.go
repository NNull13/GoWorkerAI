package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestFailedDeliveryNeedsAPerson(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"agent":{"adapter":"fake"}},
		"rails":{"git":{"protected_branches":["release"]}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`
	rev, err := db.Publish(ctx, "none", []byte(config), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	finish := func(status tasks.Status, work tasks.Delivery) tasks.Task {
		if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		task, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Finish(ctx, task.ID, task.AttemptID, status, "", work); err != nil {
			t.Fatal(err)
		}
		return task
	}
	empty := finish(tasks.Succeeded, tasks.Delivery{})
	task := finish(tasks.Succeeded, tasks.Delivery{Branch: "goworker/x", Commit: strings.Repeat("a", 40)})
	failure := `{"into":"it's","method":"squash","keep_branch":true,"reason":"the merge into it's has conflicts","conflicts":["a.go"]}`
	if err := db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.DeliveryFailed, Data: json.RawMessage(failure)}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Specs: manifest.Adapters{{Name: agents.Fake}}, Workspace: gitws.New()}), db, testOperatorToken)
	get := func(path string, into any) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		if err := json.Unmarshal(w.Body.Bytes(), into); w.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body)
		}
	}
	var inbox client.Inbox
	get("/inbox", &inbox)
	want := []string{"goworker deliver " + task.ID + ` --into 'it'\''s' --squash --keep-branch`, "goworker handle " + task.ID + ` --note "..."`}
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != client.InboxDelivery || inbox.Items[0].TaskID != task.ID ||
		inbox.Items[0].Reason == "" || !slices.Equal(inbox.Items[0].Conflicts, []string{"a.go"}) || !slices.Equal(inbox.Items[0].NextActions, want) {
		t.Fatalf("inbox = %+v", inbox)
	}
	if len(inbox.Ready) != 0 {
		t.Errorf("ready = %+v, want none while the delivery is a failure", inbox.Ready)
	}
	var detail client.Task
	get("/tasks/"+task.ID, &detail)
	if detail.Integration == nil || detail.Integration.State != client.IntegrationFailed || detail.Integration.At == nil {
		t.Errorf("integration = %+v", detail.Integration)
	}

	scoped := createToken(t, handler, "bot")
	for _, tt := range []struct {
		name, id, body, token string
		status                int
		code                  string
	}{
		{"no token", task.ID, "{}", "", http.StatusUnauthorized, "OPERATOR_TOKEN"},
		{"unknown field", task.ID, `{"push":true}`, testOperatorToken, http.StatusBadRequest, "INVALID"},
		{"unconfirmed protected branch", task.ID, `{"into":"release"}`, testOperatorToken, http.StatusConflict, "RAIL_BLOCKED"},
		{"wrong confirmation", task.ID, `{"into":"release","confirm_protected":"main"}`, testOperatorToken, http.StatusConflict, "RAIL_BLOCKED"},
		{"scoped token", task.ID, `{}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"scoped token that confirms the protected branch", task.ID, `{"into":"release","confirm_protected":"release"}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"scoped token with a dry run", task.ID, `{"dry_run":true}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"no work", empty.ID, "{}", testOperatorToken, http.StatusConflict, "CONFLICT"},
		{"unknown task", "t_9999", "{}", testOperatorToken, http.StatusNotFound, "NOT_FOUND"},
	} {
		if w := postJSON(handler, "/tasks/"+tt.id+"/deliver", tt.body, tt.token); w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
			t.Errorf("%s: %d %s, want %d %s", tt.name, w.Code, w.Body, tt.status, tt.code)
		}
	}

	// A list says only where finished deliveries went, so a commit leads to its task.
	listed := func() *client.Integration {
		var page client.TaskPage
		get("/tasks", &page)
		return page.Tasks[len(page.Tasks)-1].Integration
	}
	if got := listed(); got != nil {
		t.Errorf("listed integration of a failed delivery = %+v", got)
	}

	if w := postJSON(handler, "/tasks/"+task.ID+"/handle", `{"note":"merged by hand"}`, testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("handle = %d %s", w.Code, w.Body)
	}
	get("/inbox", &inbox)
	if len(inbox.Items) != 0 {
		t.Errorf("inbox after handle = %+v", inbox)
	}

	if err := db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.Delivered, Data: json.RawMessage(`{"into":"develop","commit":"abc"}`)}); err != nil {
		t.Fatal(err)
	}
	if got := listed(); got == nil || got.State != client.IntegrationDelivered || got.Into != "develop" || got.Commit != "abc" {
		t.Errorf("listed integration = %+v", got)
	}

	finished := finish(tasks.Succeeded, tasks.Delivery{Branch: "goworker/y", Commit: strings.Repeat("b", 40)})
	inbox = client.Inbox{}
	get("/inbox", &inbox)
	if len(inbox.Items) != 0 || len(inbox.Ready) != 1 || inbox.Ready[0].Kind != client.InboxReady || inbox.Ready[0].TaskID != finished.ID ||
		inbox.Ready[0].NextActions[0] != "goworker deliver "+finished.ID {
		t.Errorf("inbox with finished work = %+v", inbox)
	}
}
