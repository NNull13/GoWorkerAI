package hub

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type memoWorkspace struct{ stubWorkspace }

func (memoWorkspace) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	return "", "", workspaces.ErrNoChanges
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
	revision, err := db.Publish(ctx, "none", data, storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "demo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	parseCount := 0
	s := New(Deps{StateDir: t.TempDir(), Store: db, Workspace: memoWorkspace{}, NewAgent: fakeFactory, Specs: testAdapters()})
	s.catalogs.parse = func(data []byte, specs manifest.Adapters) (workflows.Catalog, error) {
		parseCount++
		return manifest.Parse(data, specs)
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
		if _, err := s.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
			t.Fatal(err)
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
	s := Hub{catalogs: catalogMemo{parse: func(data []byte, _ manifest.Adapters) (workflows.Catalog, error) {
		calls++
		if len(data) == 0 {
			return workflows.Catalog{}, errors.New("invalid revision")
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
		rev := tasks.Revision{ID: strconv.Itoa(i), Data: []byte("valid")}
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

// A revision published before a publication-only rule (a team without a
// coordinator) must stay usable: publishing over it and running its pinned
// tasks must not re-validate it with the current publication rules.
func TestPublishOverRevisionPredatingCoordinatorRule(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	old := []byte(`{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"agent":{"adapter":"fake"}},
		"team":{"ada":{"profile":"agent","role":"Engineer","description":"Builds."}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"first","type":"agent","profile":"agent"},
			{"id":"gate","type":"approval","of":["first"]}
		]}}
	}`)
	if _, _, err := manifest.ParseSnapshot(old, testAdapters()); err == nil {
		t.Fatal("the old snapshot must not pass the publication rules")
	}
	revision, err := db.Publish(ctx, "none", old, storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{StateDir: t.TempDir(), Store: db, Workspace: memoWorkspace{}, NewAgent: fakeFactory, Specs: testAdapters()})
	if _, err := s.catalog(revision); err != nil {
		t.Fatalf("catalog of the stored revision: %v", err)
	}
	next := []byte(`{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"tools":[{"name":"task.submit","kind":"hub","workflows":["demo"]}],
		"profiles":{"coord":{"adapter":"fake","tools":["task.submit"]},"agent":{"adapter":"fake"}},
		"team":{"pilot":{"profile":"coord","role":"coordinator","description":"Queues."}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"first","type":"agent","profile":"agent"},
			{"id":"gate","type":"approval","of":["first"]}
		]}}
	}`)
	if _, err := s.Publish(ctx, next, revision.ID, true); err != nil {
		t.Fatalf("Publish over the old active revision: %v", err)
	}
	var publishErr *Error
	if _, err := s.Publish(ctx, old, "none", true); !errors.As(err, &publishErr) || publishErr.Kind != ConfigInvalid {
		t.Fatalf("publishing a team without a coordinator = %v, want ConfigInvalid", err)
	}
}
