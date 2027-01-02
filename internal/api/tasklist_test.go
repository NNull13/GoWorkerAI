package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestTaskListQuery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		query      string
		wantLimit  int
		wantBefore string
		wantErr    bool
	}{
		{"defaults", "", 200, "", false},
		{"limit", "limit=5", 5, "", false},
		{"limit capped", "limit=5000", 1000, "", false},
		{"before", "limit=2&before=t_7", 2, "t_7", false},
		{"zero limit", "limit=0", 0, "", true},
		{"negative limit", "limit=-1", 0, "", true},
		{"limit not a number", "limit=many", 0, "", true},
		{"repeated limit", "limit=1&limit=2", 0, "", true},
		{"unknown parameter", "after=3", 0, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			limit, before, err := taskListQuery(tt.query)
			if (err != nil) != tt.wantErr || limit != tt.wantLimit || before != tt.wantBefore {
				t.Fatalf("taskListQuery(%q) = %d, %q, %v; want %d, %q, error %v", tt.query, limit, before, err, tt.wantLimit, tt.wantBefore, tt.wantErr)
			}
		})
	}
}

func TestListedInputs(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 200)
	clipped := strings.Repeat("é", 128) + "…"
	tests := []struct {
		name   string
		inputs string
		want   string
		whole  bool
	}{
		{"empty", `{}`, `{}`, true},
		{"not an object", `[1]`, `{}`, false},
		{"title fields", `{"board_id":"OPT-1","summary":"Do it","secret":"x"}`, `{"board_id":"OPT-1","summary":"Do it"}`, false},
		{"board ID and other text", `{"board_id":"OPT-1","task":"Fix it\nmore"}`, `{"board_id":"OPT-1","task":"Fix it"}`, false},
		{"blank title fields", `{"board_id":" ","summary":"","brief":"Fix\nmore"}`, `{"brief":"Fix"}`, false},
		{"first line of the main text", `{"brief":"\n  First line \nsecond"}`, `{"brief":"First line"}`, false},
		{"preferred key first", `{"a":"other","goal":"goal line","brief":"brief line"}`, `{"brief":"brief line"}`, false},
		{"other keys in name order", `{"zeta":"z","alpha":"a"}`, `{"alpha":"a"}`, false},
		{"skips values that are not text", `{"brief":7,"issue":"  ","name":"n"}`, `{"name":"n"}`, false},
		{"everything fits", `{"board_id":"OPT-1","task":"Fix it"}`, `{"board_id":"OPT-1","task":"Fix it"}`, true},
		{"clips on a character boundary", `{"summary":"` + long + `"}`, `{"summary":"` + clipped + `"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, clipped := listedInputs(json.RawMessage(tt.inputs)); string(got) != tt.want || clipped == tt.whole {
				t.Fatalf("listedInputs(%s) = %s, clipped %v, want %s", tt.inputs, got, clipped, tt.want)
			}
		})
	}
}

func TestListTasksPagesWithClippedInputsAndFullDetail(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	full := `{"board_id":"OPT-1","summary":"Short","brief":"` + strings.Repeat("x", 5000) + `"}`
	submit := func(inputs string) tasks.Task {
		t.Helper()
		task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Inputs: json.RawMessage(inputs), Signature: strings.Repeat("0", 64)})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	// Three finished tasks, the last two with the same inputs, and one queued.
	for _, status := range []tasks.Status{tasks.Succeeded, tasks.Failed, tasks.Failed} {
		submit(full)
		claimed, claimErr := db.Claim(ctx)
		if claimErr != nil {
			t.Fatal(claimErr)
		}
		if err = db.Finish(ctx, claimed.ID, claimed.AttemptID, status, "", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	submit(`{"summary":"queued"}`)
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	get := func(path string, out any) int {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatalf("GET %s: %v %s", path, err, w.Body)
			}
		}
		return w.Code
	}

	tests := []struct {
		name     string
		path     string
		wantIDs  []string
		wantNext string
	}{
		{"newest page keeps the unfinished task", "/tasks?limit=1", []string{"t_0003", "t_0004"}, "t_0003"},
		{"older page", "/tasks?limit=1&before=t_0003", []string{"t_0002", "t_0004"}, "t_0002"},
		{"last page", "/tasks?limit=2&before=t_0003", []string{"t_0001", "t_0002", "t_0004"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var page client.TaskPage
			if code := get(tt.path, &page); code != http.StatusOK {
				t.Fatalf("GET %s = %d", tt.path, code)
			}
			var ids []string
			for _, task := range page.Tasks {
				ids = append(ids, task.ID)
				if len(task.Inputs) > 400 {
					t.Errorf("%s lists %d bytes of inputs", task.ID, len(task.Inputs))
				}
			}
			if strings.Join(ids, " ") != strings.Join(tt.wantIDs, " ") || page.Next != tt.wantNext {
				t.Fatalf("ids = %v next %q, want %v next %q", ids, page.Next, tt.wantIDs, tt.wantNext)
			}
		})
	}

	var page client.TaskPage
	get("/tasks", &page)
	wantInputs := `{"board_id":"OPT-1","brief":"` + strings.Repeat("x", maxListedText) + `…","summary":"Short"}`
	if string(page.Tasks[0].Inputs) != wantInputs {
		t.Fatalf("listed inputs = %s", page.Tasks[0].Inputs)
	}
	for i, wantSuperseded := range []bool{false, true, false, false} {
		if page.Tasks[i].Superseded != wantSuperseded {
			t.Errorf("%s superseded = %v, want %v", page.Tasks[i].ID, page.Tasks[i].Superseded, wantSuperseded)
		}
	}

	var detail client.Task
	if code := get("/tasks/t_0001", &detail); code != http.StatusOK || string(detail.Inputs) != full || detail.Superseded {
		t.Fatalf("detail = %d inputs %d bytes superseded %v, want the full inputs", code, len(detail.Inputs), detail.Superseded)
	}
	for _, path := range []string{"/tasks?limit=0", "/tasks?limit=x", "/tasks?after=1"} {
		if code := get(path, &page); code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", path, code)
		}
	}
}
