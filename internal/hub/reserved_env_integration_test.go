package hub

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// TestLegacyReservedToolEnvironment covers an upgrade from a release that let
// tool environments name GOWORKER_STATE_DIR: the stored revision stays
// readable, the runtime withholds the reserved entries, and the operator can
// publish a corrected revision over it.
func TestLegacyReservedToolEnvironment(t *testing.T) {
	ctx := t.Context()
	stateDir := t.TempDir()
	t.Setenv("GOWORKER_STATE_DIR", stateDir)
	t.Setenv("GOWORKER_TEST_KEEP", "kept-value")
	tool := func(env string) string {
		return strings.Replace(runConfig, `"projects":`, `"tools":[{"name":"legacy","kind":"mcp","command":"/bin/server","protocol_version":"2025-06-18","mode":"direct","expose":["read"],"effect":false,"env":{`+env+`}}],
	"projects":`, 1)
	}
	legacy := strings.Replace(tool(`"TOKEN":"env:GOWORKER_STATE_DIR","GOWORKER_STATE_DIR":"env:HOME","KEEP":"env:GOWORKER_TEST_KEEP"`), `{"adapter":"fake"}`, `{"adapter":"fake","tools":["legacy"]}`, 1)
	corrected := strings.Replace(tool(`"KEEP":"env:GOWORKER_TEST_KEEP"`), `{"adapter":"fake"}`, `{"adapter":"fake","tools":["legacy"]}`, 1)

	db := openTestStore(t)
	capture := &mcpCaptureAgent{}
	h := New(Deps{Store: db, StateDir: stateDir, Specs: testAdapters(), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})

	// New publications may not name the reserved variable.
	var failure *Error
	if _, err := h.Publish(ctx, []byte(legacy), "none", true); !errors.As(err, &failure) || failure.Kind != ConfigInvalid || !strings.Contains(err.Error(), "GOWORKER_STATE_DIR is reserved") {
		t.Fatalf("publishing the reserved variable: %v", err)
	}
	// A revision stored by an earlier release bypassed that rule.
	if _, err := manifest.Parse([]byte(legacy), testAdapters()); err != nil {
		t.Fatalf("stored legacy revision is unreadable: %v", err)
	}
	active, err := db.Publish(ctx, "none", []byte(legacy), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.catalog(active)
	if err != nil {
		t.Fatalf("load legacy revision: %v", err)
	}

	stream := &stepOutput{attempt: &attemptOutput{hub: h}}
	if _, err := h.executeStep(context.Background(), cfg, workflows.Project{}, tasks.Task{}, workflows.Step{ID: "implement", Kind: workflows.StepAgent, Profile: "agent"}, "", t.TempDir(), "", nil, stream, 0, nil, ""); err == nil {
		t.Fatal("expected capture error")
	}
	want := []agents.MCPServer{{Name: "legacy", Command: "/bin/server", Env: []string{"KEEP=kept-value"}}}
	if !reflect.DeepEqual(capture.step.MCPServers, want) {
		t.Fatalf("servers = %#v, want %#v", capture.step.MCPServers, want)
	}

	revision, err := h.Publish(ctx, []byte(corrected), active.ID, false)
	if errors.As(err, &failure) && failure.Kind == AuthorityConfirmation {
		revision, err = h.Publish(ctx, []byte(corrected), active.ID, true)
	}
	if err != nil {
		t.Fatalf("publish corrected revision: %v", err)
	}
	if current, err := db.Active(ctx); err != nil || current.ID != revision.ID || current.ID == active.ID {
		t.Fatalf("active = %+v, %v; want %s", current, err, revision.ID)
	}
}
