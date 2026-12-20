package hub

import (
	"context"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

type completionWorkspace struct {
	workspaces.Workspace
	removed bool
}

func (w *completionWorkspace) Remove(context.Context, string, string) error {
	w.removed = true
	return nil
}

func TestCompleteUnsuccessfulTasksSkipsDelivery(t *testing.T) {
	for _, status := range []tasks.Status{tasks.Failed, tasks.Cancelled, tasks.Interrupted} {
		t.Run(string(status), func(t *testing.T) {
			ctx := context.Background()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			ws := &completionWorkspace{}
			s := New(Deps{Store: db, Workspace: ws, StateDir: t.TempDir()})
			s.complete(task, "project", status, errors.New("test failure"))
			if want := status != tasks.Interrupted; ws.removed != want {
				t.Errorf("removed worktree = %v, want %v", ws.removed, want)
			}
			finished, err := db.Get(ctx, task.ID)
			if err != nil || finished.Status != status || finished.Delivery != nil || finished.Reason != "test failure" {
				t.Fatalf("finished task = %+v, %v", finished, err)
			}
		})
	}
}
