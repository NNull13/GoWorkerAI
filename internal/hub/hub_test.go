package hub

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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
	for _, tt := range []struct {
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
		if !errors.As(tt.err, &failure) || failure.Kind != tt.kind {
			t.Errorf("error = %v, want kind %d", tt.err, tt.kind)
		}
	}
}

func TestRefusedTargetNamesWhatTheCallerMayRead(t *testing.T) {
	t.Parallel()
	many := make([]string, 12)
	for i := range many {
		many[i] = "p" + string(rune('a'+i))
	}
	cfg := workflows.Catalog{
		Workflows: map[string]workflows.Workflow{
			"implement": {Projects: []string{"shop", "blog"}},
			"review":    {Projects: many},
			"lonely":    {},
		},
		Projects: map[string]workflows.Project{"shop": {}, "blog": {}, "docs": {}},
	}
	for _, tt := range []struct {
		name string
		req  storage.Request
		want string
	}{
		{"unknown workflow", storage.Request{Workflow: "nope", Project: "shop"}, `unknown workflow "nope"; workflows: implement, lonely, review`},
		{"unknown project", storage.Request{Workflow: "implement", Project: "nope"}, `unknown project "nope"; projects: blog, docs, shop`},
		{"project not allowed", storage.Request{Workflow: "implement", Project: "docs"}, `workflow "implement" is not allowed in project "docs"; projects it allows: blog, shop`},
		{"more than ten names", storage.Request{Workflow: "review", Project: "docs"}, `workflow "review" is not allowed in project "docs"; projects it allows: pa, pb, pc, pd, pe, pf, pg, ph, pi, pj and 2 more`},
		{"no project allowed", storage.Request{Workflow: "lonely", Project: "docs"}, `workflow "lonely" is not allowed in project "docs"; projects it allows: none`},
		{"agent", storage.Request{Workflow: "nope", Project: "shop", Source: "agent"}, "workflow or allowed project not found"},
		{"scoped token", storage.Request{Workflow: "implement", Project: "docs", Source: "token/bot"}, "workflow or allowed project not found"},
		{"trigger", storage.Request{Workflow: "implement", Project: "nope", Source: "trigger/intake"}, "workflow or allowed project not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := refusedTarget(cfg, tt.req); got.Error() != tt.want {
				t.Fatalf("refusedTarget = %q, want %q", got, tt.want)
			}
		})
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

func TestPublishReturnsSortedAuthorityChanges(t *testing.T) {
	dir := t.TempDir()
	h := New(Deps{Store: openTestStore(t), Workspace: &stubWorkspace{}, StateDir: dir, Specs: testAdapters(), NewAgent: fakeFactory})
	first, err := h.Publish(t.Context(), []byte(runConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(runConfig, `"profiles":{"agent":{"adapter":"fake"}}`, `"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}}`, 1)
	_, err = h.Publish(t.Context(), []byte(widened), first.ID, false)
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != AuthorityConfirmation {
		t.Fatalf("want authority confirmation, got %v", err)
	}
	if len(failure.Changes) == 0 || !slices.IsSorted(failure.Changes) || !slices.Contains(failure.Changes, "profile/agent") {
		t.Fatalf("changes %q", failure.Changes)
	}
	if !strings.Contains(failure.Error(), "--yes") {
		t.Fatalf("CLI message changed: %v", failure)
	}
}

var updateGolden = flag.Bool("update", false, "rewrite golden files in testdata")

// testdata is compiled into the test binary, so a cached pass stays valid in
// another checkout: Go keys files opened at run time by their absolute path.
//
//go:embed testdata
var testdata embed.FS

// The three hashes below are the policy contract: approvals and pinned
// authority stored by one build must keep matching in the next. A change to
// any golden file is a deliberate, changelogged behavior change.

func goldenConfig(t *testing.T) workflows.Catalog {
	t.Helper()
	data, err := testdata.ReadFile("testdata/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := manifest.Parse(data, testAdapters())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	if *updateGolden {
		if err := os.WriteFile(filepath.Join("testdata", name), []byte(got+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := testdata.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got+"\n" {
		t.Fatalf("%s changed:\n got: %s\nwant: %s", name, got, want)
	}
}

func TestGoldenAuthorityHash(t *testing.T) {
	got, ok := workflows.Authority(goldenConfig(t), "sandbox", "demo")
	if !ok {
		t.Fatal("authority absent for the fixture task")
	}
	checkGolden(t, "authority.golden", got)
}

func fixtureSubject(snapshot string) tasks.Subject[workflows.StepEvidence] {
	return tasks.Subject[workflows.StepEvidence]{
		Policy:   "policy-fixture",
		Snapshot: snapshot,
		Evidence: []workflows.StepEvidence{
			{Step: "implement", Snapshot: "snap-1", Report: "artifacts/t1/implement.diff", Log: "artifacts/t1/implement.log", Output: "done"},
			{Step: "check", Snapshot: snapshot, Report: "artifacts/t1/check.diff", Log: "artifacts/t1/check.log"},
		},
	}
}

func TestGoldenApprovalSubject(t *testing.T) {
	subject := fixtureSubject("snap-2")
	value, err := json.Marshal(subject)
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "subject.golden.json", string(value))
	checkGolden(t, "subject.hash.golden", hashJSON(subject))
}

type stubWorkspace struct{ diff []byte }

func (stubWorkspace) Ensure(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (stubWorkspace) Remove(context.Context, string, string) error { return nil }
func (stubWorkspace) Base(context.Context, string, string, string) (string, error) {
	return "0123abc", nil
}

func (w stubWorkspace) Evidence(context.Context, string, string, string, string) ([]byte, error) {
	return w.diff, nil
}

func (stubWorkspace) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	panic("unexpected delivery in snapshot test")
}

func TestGoldenSnapshotHash(t *testing.T) {
	ws := stubWorkspace{diff: []byte("diff --git a/README.md b/README.md\n+changed\n")}
	snapshot, diff, err := worktree{ws: ws, project: "/repo", path: "/ws", artifacts: "/art", base: "0123abc"}.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) == 0 {
		t.Fatal("empty diff")
	}
	checkGolden(t, "snapshot.golden", snapshot)
}

func TestUngrantedToolChangeLeavesApprovalValid(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	h := New(Deps{Store: db, Workspace: stubWorkspace{diff: []byte("original workspace")}, NewAgent: fakeFactory, Specs: testAdapters(), StateDir: t.TempDir()})
	initial := strings.Replace(runConfig, `"projects":`, `"tools":[{"name":"task.status","kind":"hub"}], "projects":`, 1)
	revision, err := h.Publish(ctx, []byte(initial), "none", false)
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
	h.run(ctx, task)
	approval := soleApproval(t, db)
	changed := strings.Replace(initial, "task.status", "task.note", 1)
	if _, err := h.Publish(ctx, []byte(changed), revision.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatalf("decision: %v", err)
	}
	stored, err := db.Approval(ctx, approval.ID)
	if err != nil || stored.State != tasks.Approved {
		t.Fatalf("approval: %+v, %v", stored, err)
	}
}
