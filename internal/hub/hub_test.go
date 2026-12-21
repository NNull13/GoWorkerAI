package hub

import (
	"errors"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func testAdapters() manifest.Adapters {
	return manifest.Adapters{
		{Name: agents.Fake},
		{Name: agents.Codex, AcceptsExecutable: true, Policies: codex.Policies()},
	}
}

func fakeFactory(string, agents.Options) (agents.Agent, error) {
	return fake.New(fake.Config{}), nil
}

func TestInvalidRequestsFailBeforeStorage(t *testing.T) {
	ctx := t.Context()
	h := New(Deps{})
	_, missingExpect := h.Publish(ctx, nil, "", false)
	_, badConfig := h.Publish(ctx, []byte("{"), "none", false)
	_, _, missingWorkflow := h.Submit(ctx, storage.Request{Project: "repo"})
	_, _, badInputs := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo", Inputs: []byte("[]")})
	_, missingReason := h.Decide(ctx, "approval", "hash", tasks.Reject, " ")
	for _, tc := range []struct {
		err  error
		kind ErrorKind
	}{
		{missingExpect, ExpectRequired},
		{badConfig, ConfigInvalid},
		{missingWorkflow, InputInvalid},
		{badInputs, InputInvalid},
		{missingReason, ReasonRequired},
	} {
		var failure *Error
		if !errors.As(tc.err, &failure) || failure.Kind != tc.kind {
			t.Errorf("error = %v, want kind %d", tc.err, tc.kind)
		}
	}
}

func TestPublishDispatchConfirmation(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	h := New(Deps{Store: db, Specs: testAdapters()})
	withSlots := strings.Replace(runConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
	withProject := strings.Replace(runConfig, `"root"`, `"max_parallel":2,"root"`, 1)
	withBoth := strings.Replace(withSlots, `"root"`, `"max_parallel":2,"root"`, 1)
	expectConfirmation := func(config, expected, changes string) {
		t.Helper()
		_, err := h.Publish(ctx, []byte(config), expected, false)
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != AuthorityConfirmation ||
			!strings.Contains(err.Error(), "authority changed in "+changes+";") {
			t.Fatalf("Publish = %v, want confirmation for %s", err, changes)
		}
		select {
		case <-h.notify.wake:
			t.Fatal("rejected publish signalled the scheduler")
		default:
		}
	}

	expectConfirmation(withSlots, "none", "dispatch/max_slots")
	expectConfirmation(withProject, "none", "dispatch/project/repo")
	expectConfirmation(withBoth, "none", "dispatch/max_slots, dispatch/project/repo")
	active, err := h.Publish(ctx, []byte(runConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.notify.wake:
	default:
		t.Fatal("initial publish did not signal the scheduler")
	}
	expectConfirmation(withBoth, active.ID, "dispatch/max_slots, dispatch/project/repo")
	raised, err := h.Publish(ctx, []byte(withBoth), active.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.notify.wake:
	default:
		t.Fatal("successful publish did not signal the scheduler")
	}

	for range 2 {
		if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.Claim(ctx); err != nil {
			t.Fatalf("claim with raised limits: %v", err)
		}
	}
	if _, err := h.Publish(ctx, []byte(runConfig), raised.ID, true); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("confirmed shrink with live leases = %v", err)
	}
	if _, err := h.Publish(ctx, []byte(withBoth), raised.ID, false); err != nil {
		t.Fatalf("unchanged limits required confirmation: %v", err)
	}
}

func TestPublishDispatchDecreaseWithoutConfirmation(t *testing.T) {
	ctx := t.Context()
	h := New(Deps{Store: openTestStore(t), Specs: testAdapters()})
	config := strings.Replace(runConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
	config = strings.Replace(config, `"root"`, `"max_parallel":2,"root"`, 1)
	active, err := h.Publish(ctx, []byte(config), "none", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(ctx, []byte(runConfig), active.ID, false); err != nil {
		t.Fatalf("decreasing unused limits: %v", err)
	}
}
