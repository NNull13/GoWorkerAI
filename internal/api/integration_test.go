package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestGetTaskReturnsPerStepRowsForTwoStepFakeRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	h := hub.New(hub.Deps{
		StateDir:   stateDir,
		SocketPath: filepath.Join(stateDir, "hub.sock"),
		Store:      db,
		Workspace:  stubWorkspace{},
		Specs:      manifest.Adapters{{Name: agents.Fake}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return fake.New(fake.Config{Message: "done"}), nil
		},
	})
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	const cfgJSON = `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{
			"writer":{"adapter":"fake"},
			"reviewer":{"adapter":"fake"}
		},
		"workflows":{"two":{"projects":["repo"],"steps":[
			{"id":"write","type":"agent","profile":"writer"},
			{"id":"review","type":"agent","profile":"reviewer"}
		]}}
	}`
	if _, err := h.Publish(ctx, []byte(cfgJSON), "none", false); err != nil {
		t.Fatal(err)
	}
	submitted, _, err := h.Submit(ctx, storage.Request{Workflow: "two", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, err := db.Get(ctx, submitted.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status == tasks.Succeeded {
			break
		}
		if cur.Status == tasks.Failed || cur.Status == tasks.Cancelled || cur.Status == tasks.Interrupted {
			t.Fatalf("task %s ended with %s: %s", cur.ID, cur.Status, cur.Reason)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for task %s (status %s)", cur.ID, cur.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	rec := httptest.NewRecorder()
	NewHandler(h, db, testOperatorToken).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tasks/"+submitted.ID, http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks/%s = %d %s", submitted.ID, rec.Code, rec.Body.String())
	}

	var got client.Task
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 2 {
		t.Fatalf("steps = %+v, want 2 rows", got.Steps)
	}
	if got.Steps[0].Step != 0 || got.Steps[0].StepID != "write" || got.Steps[0].Profile != "writer" || got.Steps[0].Provider != "fake" {
		t.Errorf("step 0 = %+v", got.Steps[0])
	}
	if got.Steps[1].Step != 1 || got.Steps[1].StepID != "review" || got.Steps[1].Profile != "reviewer" || got.Steps[1].Provider != "fake" {
		t.Errorf("step 1 = %+v", got.Steps[1])
	}

	// Verify token counts are reported and unknown cost stays explicitly null on the wire.
	var raw struct {
		Steps []map[string]any `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for i, step := range raw.Steps {
		for _, field := range []string{"duration_ms", "tokens_in", "tokens_out", "cost_micro_usd"} {
			val, ok := step[field]
			if !ok {
				t.Errorf("step %d missing field %q: %v", i, field, step)
				continue
			}
			if field == "cost_micro_usd" && val != nil {
				t.Errorf("step %d field %q = %v, want null", i, field, val)
			}
		}
		if got.Steps[i].TokensIn == nil || *got.Steps[i].TokensIn <= 0 {
			t.Errorf("step %d tokens_in = %v, want > 0", i, got.Steps[i].TokensIn)
		}
		if got.Steps[i].TokensOut == nil || *got.Steps[i].TokensOut <= 0 {
			t.Errorf("step %d tokens_out = %v, want > 0", i, got.Steps[i].TokensOut)
		}
		if got.Steps[i].CostMicroUSD != nil {
			t.Errorf("step %d cost_micro_usd = %v, want nil", i, got.Steps[i].CostMicroUSD)
		}
	}
}
