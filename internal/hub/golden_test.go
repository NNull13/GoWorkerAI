package hub

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"flag"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files in testdata")

// The three hashes below are the policy contract: approvals and pinned
// authority stored by one build must keep matching in the next. A change to
// any golden file is a deliberate, changelogged behavior change.

func goldenConfig(t *testing.T) workflows.Catalog {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "manifest.json"))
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
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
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
			{Step: "implement", Snapshot: "snap-1", Report: "/state/artifacts/t1/implement.diff", Log: "/state/artifacts/t1/implement.log", Output: "done"},
			{Step: "check", Snapshot: snapshot, Report: "/state/artifacts/t1/check.diff", Log: "/state/artifacts/t1/check.log"},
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

func (stubWorkspace) Ensure(context.Context, string, string) error { return nil }
func (stubWorkspace) Remove(context.Context, string, string) error { return nil }
func (stubWorkspace) Base(context.Context, string, string, bool) (string, error) {
	return "0123abc", nil
}
func (w stubWorkspace) Evidence(context.Context, string, string, string) ([]byte, error) {
	return w.diff, nil
}
func (stubWorkspace) Deliver(context.Context, string, string, string, string, string) (string, error) {
	panic("unexpected delivery in snapshot test")
}

func TestGoldenSnapshotHash(t *testing.T) {
	ws := stubWorkspace{diff: []byte("diff --git a/README.md b/README.md\n+changed\n")}
	snapshot, diff, err := workspaceEvidence(context.Background(), ws, "/ws", "/art", "0123abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) == 0 {
		t.Fatal("empty diff")
	}
	checkGolden(t, "snapshot.golden", snapshot)
}

func TestToolDefinitionSupersedesApproval(t *testing.T) {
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
	_, err = h.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "")
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != PolicyChanged {
		t.Fatalf("decision: %v", err)
	}
	stored, err := db.Approval(ctx, approval.ID)
	if err != nil || stored.State != tasks.Superseded {
		t.Fatalf("approval: %+v, %v", stored, err)
	}
}
