package intake_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func railsConfig(rails string) string {
	return strings.Replace(hubtest.RunConfig, `"approvals":{"timeout":"1h"}`, `"rails":`+rails, 1)
}

func TestRailsNarrowingKeepsRunningTaskAndWideningNeedsConfirmation(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	initial := railsConfig(`{"approval":{"timeout":"1h"},"paths":{"deny":["secrets/**"]},"diff":{"max_lines":100}}`)
	narrowed := railsConfig(`{"approval":{"timeout":"30m","policy":"always"},"paths":{"deny":["secrets/**","go.mod"]},"diff":{"max_lines":50},"git":{"push":"deny"}}`)
	widened := railsConfig(`{"approval":{"timeout":"30m","policy":"always"},"paths":{"deny":["go.mod"]}}`)

	var h *hub.Hub
	var narrowedRevision string
	var narrowErr error
	h = hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != agents.Fake {
				return fake.New(fake.Config{Message: "check passed"}), nil
			}
			return fake.New(fake.Config{Message: "implemented", Capture: func(agents.Step) {
				// Publish while the task's agent step is running.
				active, err := db.Active(ctx)
				if err != nil {
					narrowErr = err
					return
				}
				rev, err := h.Publish(ctx, []byte(narrowed), active.ID, false)
				narrowedRevision, narrowErr = rev.ID, err
			}}), nil
		},
	})
	first, err := h.Publish(ctx, []byte(initial), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.Runner.Run(ctx, task)
	if narrowErr != nil || narrowedRevision == "" || narrowedRevision == first.ID {
		t.Fatalf("narrowing publish without confirmation = %q, %v", narrowedRevision, narrowErr)
	}
	waiting, err := db.Get(ctx, task.ID)
	if err != nil || waiting.Status != tasks.AwaitingApproval {
		t.Fatalf("task after narrowing = %+v, %v", waiting, err)
	}
	item := hubtest.SoleApproval(t, db)
	if _, err := h.Decide(ctx, item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatalf("approval after narrowing: %v", err)
	}
	resumed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.Runner.Run(ctx, resumed)
	if done, err := db.Get(ctx, task.ID); err != nil || done.Status != tasks.Succeeded || done.Delivery == nil {
		t.Fatalf("task after approval = %+v, %v", done, err)
	}

	_, err = h.Publish(ctx, []byte(widened), narrowedRevision, false)
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Kind != fault.AuthorityConfirmation {
		t.Fatalf("widening publish = %v, want authority confirmation", err)
	}
	want := []string{"rails/demo/repo/diff.max_lines", "rails/demo/repo/paths.deny"}
	if !slices.Equal(failure.Changes, want) || !strings.Contains(err.Error(), "rails/demo/repo/paths.deny") {
		t.Fatalf("changes = %q, want %q", failure.Changes, want)
	}
	if _, err := h.Publish(ctx, []byte(widened), narrowedRevision, true); err != nil {
		t.Fatalf("confirmed widening: %v", err)
	}
}
