package hub

import (
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func testAdapters() manifest.Adapters {
	return manifest.Adapters{
		{Name: agents.Fake, DefaultShell: manifest.ShellNone},
		{
			Name: agents.Codex, DefaultShell: manifest.ShellReadOnly, AcceptsExecutable: true,
			Shells: []string{manifest.ShellReadOnly, manifest.ShellWorkspace},
		},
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
