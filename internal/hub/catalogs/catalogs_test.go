package catalogs_test

import (
	"errors"
	"strconv"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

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
	task, err := db.Submit(ctx, revision.ID, storage.Request{Project: "repo", Workflow: "demo", Signature: hubtest.Signature})
	if err != nil {
		t.Fatal(err)
	}
	parseCount := 0
	s := hub.New(hub.Deps{StateDir: t.TempDir(), Store: db, Workspace: hubtest.MemoWorkspace{}, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters()})
	s.Memo.Parse = func(data []byte, specs manifest.Adapters) (workflows.Catalog, error) {
		parseCount++
		return manifest.Parse(data, specs)
	}
	for range 2 {
		claimed, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.Runner.Run(ctx, claimed)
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
	s.Runner.Run(ctx, claimed)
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
	s := catalogs.Catalogs{Memo: catalogs.Memo{Parse: func(data []byte, _ manifest.Adapters) (workflows.Catalog, error) {
		calls++
		if len(data) == 0 {
			return workflows.Catalog{}, errors.New("invalid revision")
		}
		return workflows.Catalog{}, nil
	}}}
	bad := tasks.Revision{ID: "bad"}
	for range 2 {
		if _, err := s.Catalog(bad); err == nil {
			t.Fatal("invalid revision was accepted")
		}
	}
	for i := range catalogs.MemoLimit + 1 {
		rev := tasks.Revision{ID: strconv.Itoa(i), Data: []byte("valid")}
		if _, err := s.Catalog(rev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Catalog(tasks.Revision{ID: "0", Data: []byte("valid")}); err != nil {
		t.Fatal(err)
	}
	if calls != catalogs.MemoLimit+4 || len(s.Memo.Entries) != catalogs.MemoLimit {
		t.Fatalf("memo has %d entries after %d parses", len(s.Memo.Entries), calls)
	}
}

// A revision published before a publication-only rule (a tool told where an
// operator token is) must stay usable: publishing over it and running its pinned
// tasks must not re-validate it with the current publication rules.
func TestPublishOverRevisionPredatingPublicationRule(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	old := []byte(`{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"tools":[{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false,"env":{"PLACE":"env:GOWORKER_STATE_DIR"}}],
		"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"first","type":"agent","profile":"agent"},
			{"id":"gate","type":"approval","of":["first"]}
		]}}
	}`)
	if _, _, err := manifest.ParseSnapshot(old, hubtest.Adapters()); err == nil {
		t.Fatal("the old snapshot must not pass the publication rules")
	}
	revision, err := db.Publish(ctx, "none", old, storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	s := hub.New(hub.Deps{StateDir: t.TempDir(), Store: db, Workspace: hubtest.MemoWorkspace{}, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters()})
	if _, err := s.Catalog(revision); err != nil {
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
	var publishErr *fault.Error
	if _, err := s.Publish(ctx, old, "none", true); !errors.As(err, &publishErr) || publishErr.Kind != fault.ConfigInvalid {
		t.Fatalf("publishing a tool with a reserved variable = %v, want ConfigInvalid", err)
	}
}
