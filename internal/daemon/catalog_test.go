package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

type memoWorkspace struct{ stubWorkspace }

func (memoWorkspace) Deliver(context.Context, string, string, string, string, string) (string, error) {
	return "", workspaces.ErrNoChanges
}

func TestCatalogParsesOnceAcrossStepsAndDecisions(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	data := []byte(`{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"first","type":"agent","profile":"agent"},
			{"id":"gate1","type":"approval","of":["first"]},
			{"id":"second","type":"agent","profile":"agent"},
			{"id":"gate2","type":"approval","of":["second"]},
			{"id":"third","type":"agent","profile":"agent"}
		]}}
	}`)
	// Start with a persisted revision to exercise the memo's cold path.
	revision, err := db.Publish(ctx, "none", data)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	parseCount := 0
	s := server{
		dir: t.TempDir(), db: db, ws: memoWorkspace{}, newAgent: testRegistry().New, specs: testAdapters(),
		catalogs: catalogMemo{parse: func(data []byte, specs manifest.Adapters) (workflows.Catalog, error) {
			parseCount++
			return manifest.Parse(data, specs)
		}},
	}
	for range 2 {
		claimed, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.run(ctx, claimed)
		approvals, err := db.Approvals(ctx)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("pending approvals = %v, %v", approvals, err)
		}
		approval := approvals[0]
		body, err := json.Marshal(decisionRequest{Approve: true, Hash: approval.Hash})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/approvals/"+approval.ID, bytes.NewReader(body))
		res := httptest.NewRecorder()
		s.routes().ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("approve: HTTP %d: %s", res.Code, res.Body)
		}
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.run(ctx, claimed)
	done, err := db.Get(ctx, task.ID)
	if err != nil || done.Status != tasks.Succeeded || done.Step != 5 {
		t.Fatalf("final task = %+v, %v", done, err)
	}
	if parseCount != 1 {
		t.Errorf("parsed revision %d times, want 1", parseCount)
	}
}

func TestCatalogMemoEvictsOldestAndRetriesErrors(t *testing.T) {
	calls := 0
	s := server{catalogs: catalogMemo{parse: func(data []byte, _ manifest.Adapters) (workflows.Catalog, error) {
		calls++
		if len(data) == 0 {
			return workflows.Catalog{}, fmt.Errorf("invalid revision")
		}
		return workflows.Catalog{}, nil
	}}}
	bad := tasks.Revision{ID: "bad"}
	for range 2 {
		if _, err := s.catalog(bad); err == nil {
			t.Fatal("invalid revision was accepted")
		}
	}
	for i := range catalogMemoLimit + 1 {
		rev := tasks.Revision{ID: fmt.Sprint(i), Data: []byte("valid")}
		if _, err := s.catalog(rev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.catalog(tasks.Revision{ID: "0", Data: []byte("valid")}); err != nil {
		t.Fatal(err)
	}
	if calls != catalogMemoLimit+4 || len(s.catalogs.entries) != catalogMemoLimit {
		t.Fatalf("memo has %d entries after %d parses", len(s.catalogs.entries), calls)
	}
}
