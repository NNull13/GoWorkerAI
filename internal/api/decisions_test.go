package api

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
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
		path, body, code string
		status           int
	}{
		{"/tasks/t_0002/path", body, "CONFLICT", http.StatusConflict},
		{"/tasks/t_9999/path", body, "NOT_FOUND", http.StatusNotFound},
		{"/tasks/t_0002/path", `{"decision":"route","path":"big","more":1}`, "INVALID_REQUEST", http.StatusBadRequest},
		{"/tasks/t_0002/path", `{"path":"` + strings.Repeat("x", client.MaxChoosePathBytes) + `"}`, "too large", http.StatusBadRequest},
	} {
		w := postJSON(handler, tt.path, tt.body, testOperatorToken)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
			t.Errorf("POST %s = %d %s, want %d %s", tt.path, w.Code, w.Body, tt.status, tt.code)
		}
	}
}
