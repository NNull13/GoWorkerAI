package hub

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// revisionCounter counts the revisions a store reads.
type revisionCounter struct {
	storage.Store
	reads atomic.Int64
}

func (s *revisionCounter) Revision(ctx context.Context, id string) (tasks.Revision, error) {
	s.reads.Add(1)
	return s.Store.Revision(ctx, id)
}

// Every claim checks the budgets of the whole queue while it holds the
// admission lock that submissions wait for, so it must read each pinned
// revision once, not once per queued task.
func TestClaimReadsEachPinnedRevisionOnce(t *testing.T) {
	db := &revisionCounter{Store: openTestStore(t)}
	h := New(Deps{Store: db, NewAgent: fakeFactory, Specs: testAdapters(), StateDir: t.TempDir()})
	if _, err := h.Publish(t.Context(), []byte(runConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if _, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	db.reads.Store(0)
	if _, err := h.heldByBudget(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := db.reads.Load(); got != 1 {
		t.Fatalf("checking 20 queued tasks of one revision read %d revisions, want 1", got)
	}
}
