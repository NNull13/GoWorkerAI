package budget_test

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// revisionCounter counts the revisions and the queue reads of a store.
type revisionCounter struct {
	storage.Store
	reads, queueReads atomic.Int64
}

func (s *revisionCounter) Queued(ctx context.Context) ([]tasks.Task, error) {
	s.queueReads.Add(1)
	return s.Store.Queued(ctx)
}

func (s *revisionCounter) Revision(ctx context.Context, id string) (tasks.Revision, error) {
	s.reads.Add(1)
	return s.Store.Revision(ctx, id)
}

// Every claim checks the budgets of the whole queue while it holds the
// admission lock that submissions wait for, so it must read each pinned
// revision once, not once per queued task.
func TestClaimReadsEachPinnedRevisionOnce(t *testing.T) {
	db := &revisionCounter{Store: hubtest.OpenStore(t)}
	h := hub.New(hub.Deps{Store: db, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	if _, err := h.Publish(t.Context(), []byte(hubtest.RunConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if _, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	db.reads.Store(0)
	if _, err := h.HeldByBudget(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := db.reads.Load(); got != 1 {
		t.Fatalf("checking 20 queued tasks of one revision read %d revisions, want 1", got)
	}
}

// Without a daily budget nothing can hold a queued task, so the check that
// runs every second must not read a long queue.
func TestClaimSkipsTheQueueWithoutBudgets(t *testing.T) {
	db := &revisionCounter{Store: hubtest.OpenStore(t)}
	h := hub.New(hub.Deps{Store: db, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	if _, err := h.Publish(t.Context(), []byte(hubtest.RunConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	held, err := h.HeldByBudget(t.Context())
	if err != nil || held != nil {
		t.Fatalf("held = %v, %v; want none", held, err)
	}
	if got := db.queueReads.Load(); got != 0 {
		t.Fatalf("checking budgets without any read the queue %d times", got)
	}
}

// staleRevisions lists the revisions as they were before the newest queued task.
type staleRevisions struct {
	storage.Store
	listed []string
}

func (s *staleRevisions) QueuedRevisions(context.Context) ([]string, error) { return s.listed, nil }

// A task queued between the two reads has a revision whose budgets were not
// looked at, so it must wait for the next check instead of starting.
func TestClaimHoldsATaskQueuedDuringTheBudgetCheck(t *testing.T) {
	db := &staleRevisions{Store: hubtest.OpenStore(t)}
	h := hub.New(hub.Deps{Store: db, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	if _, err := h.Publish(t.Context(), []byte(hubtest.RunConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	budgeted := strings.Replace(hubtest.RunConfig, `"approvals":`, `"rails":{"budgets":{"tasks_per_day":9}},"approvals":`, 1)
	revision, err := h.Publish(t.Context(), []byte(budgeted), task.Revision, true)
	if err != nil {
		t.Fatal(err)
	}
	db.listed = []string{revision.ID}
	held, err := h.HeldByBudget(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{task.ID}; !slices.Equal(held, want) {
		t.Fatalf("held = %v, want %v", held, want)
	}
}
