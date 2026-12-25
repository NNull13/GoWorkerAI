package delivery_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// TestCompleteHoldsByCause checks that a failed delivery of one task holds
// only its project, while an unverified process termination pauses all.
func TestCompleteHoldsByCause(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		status     tasks.Status
		cause      error
		wantPaused bool
	}{
		{name: "failed delivery", status: tasks.Succeeded},
		{name: "unverified process termination", status: tasks.Interrupted, cause: fmt.Errorf("kill: %w", agents.ErrUncertain), wantPaused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			submitted := map[string]string{}
			for _, project := range []string{"repo", "repo", "other"} {
				task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: project, Signature: hubtest.Signature})
				if err != nil {
					t.Fatal(err)
				}
				submitted[task.ID] = project
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h := hub.New(hub.Deps{Store: db, Workspace: hubtest.FailingDeliverWorkspace{}, StateDir: t.TempDir()})
			h.Complete(task, "project", tt.status, tt.cause)
			if got, err := db.Get(ctx, task.ID); err != nil || got.Status != tasks.Interrupted {
				t.Fatalf("completed task = %+v, %v", got, err)
			}
			status, err := db.HubStatus(ctx)
			if err != nil || status.Paused != tt.wantPaused || len(status.Held) != 1 || status.Held[0].Project != "repo" {
				t.Fatalf("hub status = %+v, %v", status, err)
			}
			next, err := db.Claim(ctx)
			if tt.wantPaused {
				if !errors.Is(err, storage.ErrPaused) {
					t.Fatalf("claim while paused = %+v, %v", next, err)
				}
				return
			}
			if err != nil || submitted[next.ID] != "other" {
				t.Fatalf("claim beside a held project = %+v, %v", next, err)
			}
		})
	}
}

// The outcome of a task is not lost when it cannot be stored at once, as on a
// full disk, and a hub that stops does not wait for it.
func TestCompleteRetriesUntilTheOutcomeIsStored(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		full, tries int
		stop        bool
		want        tasks.Status
	}{
		"space again": {full: 2, tries: 3, want: tasks.Failed},
		"stopping":    {full: -1, tries: 1, stop: true, want: tasks.Running},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			store := &hubtest.FullStore{Store: db, Full: tt.full, Tried: make(chan struct{}, tt.tries)}
			h := hub.New(hub.Deps{Store: store, Workspace: hubtest.StubWorkspace{}, StateDir: t.TempDir()})
			hubtest.Quicken(h)
			if tt.stop {
				h.RetryEvery = time.Hour
				h.Stop()
			}
			h.Complete(task, "project", tasks.Failed, errors.New("step failed"))
			if got, err := db.Get(ctx, task.ID); err != nil || got.Status != tt.want || len(store.Tried) != tt.tries {
				t.Errorf("task = %+v, %v, after %d tries", got, err, len(store.Tried))
			}
		})
	}
}
