package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestTaskShowsTheDecisionItWaitsOn(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// The question survives a revision that this build cannot read any more.
	rev, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	waiting, err := db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	question := `{"step":"route","missing":["classify.amount"],"readings":[{"path":"big","field":"classify.amount","is":"equals","value":"1","met":"unknown"}]}`
	if err := db.PauseDecision(t.Context(), waiting.ID, waiting.AttemptID, "", []byte(question)); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)

	if task := getFeedJSON[client.Task](t, handler, "/tasks/"+waiting.ID); task.Question == nil || task.Question.Step != "route" ||
		!slices.Equal(task.Question.Missing, []string{"classify.amount"}) || len(task.Question.Readings) != 1 || task.Question.Readings[0].Is != "equals" || len(task.Decisions) != 0 {
		t.Errorf("task = %+v", task)
	}
	if inbox := getFeedJSON[client.Inbox](t, handler, "/inbox"); len(inbox.Items) != 1 || inbox.Items[0].StepID != "route" || inbox.Items[0].Question == nil ||
		!slices.Equal(inbox.Items[0].NextActions, []string{"goworker cancel " + waiting.ID}) || !inbox.Items[0].NeedsPerson() {
		t.Errorf("inbox = %+v", inbox)
	}
	const body = `{"decision":"route","path":"big"}`
	for _, tt := range []struct {
		name, path, body, code string
		status                 int
	}{
		{"task that does not wait", "/tasks/t_0002/path", body, "CONFLICT", http.StatusConflict},
		{"no such task", "/tasks/t_9999/path", body, "NOT_FOUND", http.StatusNotFound},
		{"unknown field", "/tasks/t_0002/path", `{"decision":"route","path":"big","more":1}`, "INVALID_REQUEST", http.StatusBadRequest},
		{"body over the limit", "/tasks/t_0002/path", `{"path":"` + strings.Repeat("x", client.MaxChoosePathBytes) + `"}`, "too large", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := postJSON(handler, tt.path, tt.body, testOperatorToken)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
				t.Errorf("POST %s = %d %s, want %d %s", tt.path, w.Code, w.Body, tt.status, tt.code)
			}
		})
	}
}

func TestPersonChoosesThePathOfATask(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: stubWorkspace{}, Specs: manifest.Adapters{{Name: agents.Fake}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return fake.New(fake.Config{Message: "done"}), nil }})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	const config = `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"reader":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"inputs":{"amount":{"type":"decimal"}},"steps":[
			{"id":"read","type":"agent","profile":"reader"},
			{"id":"route","type":"decision","paths":[
				{"name":"big","label":"Big invoice","rules":[{"field":"input.amount","is":"greater_than","value":"1000"}],"steps":[{"id":"check-twice","type":"agent","profile":"reader"}]},
				{"name":"none","rules":[{"field":"input.amount","is":"equals","value":"0"}],"then":"finish"}
			]},
			{"id":"ok","type":"approval","of":["read"]}
		]}}
	}`
	if _, err := h.Publish(ctx, []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(h, db, testOperatorToken)
	waitFor := func(status client.TaskStatus) client.Task {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			current := getFeedJSON[client.Task](t, handler, "/tasks/"+task.ID)
			if current.Status == status {
				return current
			}
			if current.Status.Terminal() || time.Now().After(deadline) {
				t.Fatalf("task = %+v, want %s", current, status)
			}
		}
	}
	waitFor(client.TaskPaused)
	item := getFeedJSON[client.Inbox](t, handler, "/inbox").Items[0]
	paths := []client.DecisionPath{{Name: "big", Label: "Big invoice"}, {Name: "none", Finish: true}, {Name: "else"}}
	actions := []string{"goworker choose t_0001 big", "goworker choose t_0001 none", "goworker choose t_0001 else", "goworker cancel t_0001"}
	if item.Question == nil || !slices.Equal(item.Question.Paths, paths) || !slices.Equal(item.NextActions, actions) {
		t.Fatalf("inbox item = %+v", item)
	}
	if w := postJSON(handler, "/tasks/t_0001/path", `{"decision":"route","path":"small"}`, testOperatorToken); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INPUT_INVALID") || !strings.Contains(w.Body.String(), "big, none, else") {
		t.Errorf("unknown path = %d %s", w.Code, w.Body)
	}
	if w := postJSON(handler, "/tasks/t_0001/path", `{"decision":"route","path":"big"}`, testOperatorToken); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"r`) {
		t.Fatalf("choose = %d %s", w.Code, w.Body)
	}
	waiting := waitFor(client.TaskAwaitingApproval)
	if waiting.Question != nil || len(waiting.Decisions) != 1 || waiting.Decisions[0].Path != "big" || waiting.Decisions[0].Label != "Big invoice" || waiting.Decisions[0].By != client.DecidedByPerson {
		t.Errorf("decisions = %+v, question = %+v", waiting.Decisions, waiting.Question)
	}
	if w := postJSON(handler, "/tasks/t_0001/path", `{"decision":"route","path":"none"}`, testOperatorToken); w.Code != http.StatusConflict {
		t.Errorf("second choice = %d %s", w.Code, w.Body)
	}
}

func TestTryDecision(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	const step = `{"id":"route","type":"decision","paths":[{"name":"big","label":"Big invoice","rules":[{"field":"input.amount","is":"greater_than","value":"1000"}]}]%s}`
	try := func(more, values string) *httptest.ResponseRecorder {
		return postJSON(handler, "/decisions/try", `{"decision":`+strings.Replace(step, "%s", more, 1)+`,"values":`+values+`}`, testOperatorToken)
	}
	for _, tt := range []struct{ name, more, values, path, label, by string }{
		{"path of its rules", "", `{"input.amount":1000.01}`, "big", "Big invoice", client.DecidedByRules},
		{"last path", "", `{"input.amount":1000}`, "else", "", client.DecidedByRules},
		{"a person chooses", "", `{"input.amount":null}`, "", "", ""},
		{"path for a missing value", `,"unknown":"big"`, `{}`, "big", "Big invoice", client.DecidedByUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := decodeFeedJSON[client.TaskDecision](t, try(tt.more, tt.values))
			if got.Path != tt.path || got.Label != tt.label || got.By != tt.by || len(got.Readings) != 1 {
				t.Errorf("decision = %+v, want %q by %q", got, tt.path, tt.by)
			}
		})
	}
	for _, tt := range []struct{ name, more, values, want string }{
		{"field that no rule reads", "", `{"amount":1}`, "INPUT_INVALID"},
		{"wrong decision", `,"unknown":"small"`, `{}`, "CONFIG_INVALID"},
		{"body over the limit", "", `{"input.amount":"` + strings.Repeat("x", client.MaxTryDecisionBytes) + `"}`, "too large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if w := try(tt.more, tt.values); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tt.want) {
				t.Errorf("POST = %d %.200s, want %d %s", w.Code, w.Body, http.StatusBadRequest, tt.want)
			}
		})
	}
	if list, err := db.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("tasks = %+v, %v, want none", list, err)
	}
}

func TestDecisionOf(t *testing.T) {
	t.Parallel()
	data := json.RawMessage(`{"to":"ana"}`)
	for _, tt := range []struct {
		name    string
		req     client.DecisionRequest
		want    tasks.Decision
		answer  tasks.ActionAnswer
		wantErr string
	}{
		{"approve", client.DecisionRequest{Decision: "approve", Data: data, ConfirmProtected: "main"}, tasks.Approve, tasks.ActionAnswer{Data: data, ConfirmProtected: "main"}, ""},
		{"skip", client.DecisionRequest{Decision: "skip"}, tasks.Approve, tasks.ActionAnswer{Answer: tasks.AnswerSkip}, ""},
		{"done", client.DecisionRequest{Decision: "done"}, tasks.Approve, tasks.ActionAnswer{Answer: tasks.AnswerDone}, ""},
		{"none", client.DecisionRequest{}, "", tasks.ActionAnswer{}, "decision is required"},
		{"unknown", client.DecisionRequest{Decision: "maybe"}, "", tasks.ActionAnswer{}, "unknown decision"},
		{"data when rejecting", client.DecisionRequest{Decision: "reject", Data: data}, "", tasks.ActionAnswer{}, "only valid with approve"},
		{"feedback when skipping", client.DecisionRequest{Decision: "skip", Feedback: "x"}, tasks.Approve, tasks.ActionAnswer{}, "only valid with request_changes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := decisionOf(tt.req)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if answer := actionAnswer(tt.req); err != nil || got != tt.want || !reflect.DeepEqual(answer, tt.answer) {
				t.Errorf("decision = %s, %+v: %v", got, answer, err)
			}
		})
	}
}
