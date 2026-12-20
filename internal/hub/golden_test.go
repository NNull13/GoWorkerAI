package hub

import (
	"context"
	"encoding/json"
	"flag"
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
	data, err := os.ReadFile(filepath.Join("..", "daemon", "testdata", "manifest.json"))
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
	path := filepath.Join("..", "daemon", "testdata", name)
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
