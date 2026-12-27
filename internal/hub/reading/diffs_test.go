package reading_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// diffFixture is a running task whose steps store diffs under a hub that
// measures them from the commit of StubWorkspace.
type diffFixture struct {
	hub   *hub.Hub
	db    *sqlite.Store
	task  tasks.Task
	state string
}

func newDiffFixture(t *testing.T) *diffFixture {
	t.Helper()
	_, db, state := hubtest.NewStoredHub(t, time.Now())
	h := hub.New(hub.Deps{Store: db, StateDir: state, Workspace: hubtest.StubWorkspace{}})
	h.Memo.Parse = func([]byte, manifest.Adapters) (workflows.Catalog, error) {
		return workflows.Catalog{Projects: map[string]workflows.Project{"sandbox": {Root: "/repo"}}}, nil
	}
	f := &diffFixture{hub: h, db: db, task: hubtest.RunStored(t, db), state: state}
	if err := os.MkdirAll(filepath.Join(state, "artifacts", f.task.ID, ".fix-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *diffFixture) report(name string) string { return "artifacts/" + f.task.ID + "/" + name }

func (f *diffFixture) write(t *testing.T, report, patch string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.state, filepath.FromSlash(report)), []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
}

// record adds the event of a step that stored patch at report.
func (f *diffFixture) record(t *testing.T, kind tasks.EventKind, step, report, patch string) (snapshot string) {
	t.Helper()
	snapshot = evidence.SnapshotOf("0123abc", []byte(patch))
	data, err := json.Marshal(workflows.StepEvidence{Step: step, Report: report, Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if kind == tasks.StepCompleted {
		err = f.db.Advance(t.Context(), f.task.ID, f.task.AttemptID, storage.StepCompletion{Evidence: data})
	} else {
		err = f.db.RecordAgentEvents(t.Context(), f.task.ID, f.task.AttemptID, []tasks.Event{{Kind: kind, Data: data}})
	}
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestTaskDiffSelectsBySnapshot(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	const latin1 = "+caf\xe9\n" // a patch keeps the bytes of the file, valid UTF-8 or not
	f.write(t, f.report("implement.diff"), "+second round\n")
	f.write(t, f.report("test.diff"), "+first round\n")
	f.write(t, f.report(".fix-1/implement.diff"), latin1)
	first := f.record(t, tasks.StepCompleted, "implement", f.report("implement.diff"), "+first round\n")
	f.record(t, tasks.StepCompleted, "test", f.report("test.diff"), "+first round\n")
	second := f.record(t, tasks.StepCompleted, "implement", f.report("implement.diff"), "+second round\n")
	replaced := f.record(t, tasks.StepCompleted, "implement", f.report("implement.diff"), "+never kept\n")
	pruned := f.record(t, tasks.StepCompleted, "review", f.report("review.diff"), "+pruned\n")
	repaired := f.record(t, tasks.FixAttemptCompleted, "implement", f.report(".fix-1/implement.diff"), latin1)

	tests := []struct {
		name     string
		snapshot string
		step     string
		want     string
		wantErr  error
	}{
		{"latest is the repair", "", "implement", latin1, nil},
		{"repair by snapshot", repaired, "implement", latin1, nil},
		{"round by snapshot", second, "implement", "+second round\n", nil},
		{"another step kept the same diff", first, "test", "+first round\n", nil},
		{"replaced by a later round", replaced, "", "", storage.ErrNotFound},
		{"pruned", pruned, "", "", storage.ErrNotFound},
		{"unknown snapshot", "abc", "", "", storage.ErrNotFound},
		{"a path is not a snapshot", f.report("implement.diff"), "", "", storage.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := f.hub.TaskDiff(t.Context(), f.task.ID, tt.snapshot)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if got.Step != tt.step || string(got.Patch) != tt.want {
				t.Fatalf("diff = %q of %q, want %q of %q", got.Patch, got.Step, tt.want, tt.step)
			}
			if tt.snapshot != "" && err == nil && got.Snapshot != tt.snapshot {
				t.Fatalf("snapshot = %s, want %s", got.Snapshot, tt.snapshot)
			}
		})
	}
}

func TestTaskDiffWithoutStoredDiff(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	f.record(t, tasks.StepCompleted, "test", "", "")
	for _, id := range []string{f.task.ID, "t_9999"} {
		if _, err := f.hub.TaskDiff(t.Context(), id, ""); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("task %s: error = %v, want not found", id, err)
		}
	}
	if _, err := f.hub.TaskDiff(t.Context(), f.task.ID, ""); err == nil || err.Error() != "task "+f.task.ID+" has no stored diff" {
		t.Errorf("error = %v, want the plain text", err)
	}
}

// The recorded path decides which file is read, so one that leaves the task's
// artifacts is refused even when the content matches the snapshot.
func TestTaskDiffNeverReadsOutsideTheTask(t *testing.T) {
	t.Parallel()
	const secret = "secret\n"
	other := func(t *testing.T, f *diffFixture) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(f.state, "artifacts", "t_other"), 0o700); err != nil {
			t.Fatal(err)
		}
		f.write(t, "artifacts/t_other/implement.diff", secret)
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, f *diffFixture) (report string)
	}{
		{"another task", func(t *testing.T, f *diffFixture) string {
			other(t, f)
			return "artifacts/t_other/implement.diff"
		}},
		{"parent directory", func(t *testing.T, f *diffFixture) string {
			other(t, f)
			return f.report("../t_other/implement.diff")
		}},
		{"state file", func(t *testing.T, f *diffFixture) string {
			f.write(t, "operator.token", secret)
			return "operator.token"
		}},
		{"absolute path", func(t *testing.T, f *diffFixture) string {
			f.write(t, "operator.token", secret)
			return filepath.Join(f.state, "operator.token")
		}},
		{"link to a file", func(t *testing.T, f *diffFixture) string {
			f.write(t, "operator.token", secret)
			if err := os.Symlink(filepath.Join(f.state, "operator.token"), filepath.Join(f.state, f.report("link.diff"))); err != nil {
				t.Fatal(err)
			}
			return f.report("link.diff")
		}},
		{"link to a directory", func(t *testing.T, f *diffFixture) string {
			other(t, f)
			if err := os.Symlink(filepath.Join(f.state, "artifacts", "t_other"), filepath.Join(f.state, f.report(".fix-2"))); err != nil {
				t.Fatal(err)
			}
			return f.report(".fix-2/implement.diff")
		}},
		{"directory", func(_ *testing.T, f *diffFixture) string { return f.report(".fix-1") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDiffFixture(t)
			f.record(t, tasks.StepCompleted, "implement", tt.setup(t, f), secret)
			if got, err := f.hub.TaskDiff(t.Context(), f.task.ID, ""); err == nil || len(got.Patch) != 0 {
				t.Fatalf("diff = %q, %v; want an error", got.Patch, err)
			}
		})
	}
}

func TestTaskDiffLimit(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		size    int
		wantErr bool
	}{
		{"at the limit", reading.MaxDiffBytes, false},
		{"over the limit", reading.MaxDiffBytes + 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDiffFixture(t)
			patch := strings.Repeat("x", tt.size)
			f.write(t, f.report("implement.diff"), patch)
			f.record(t, tasks.StepCompleted, "implement", f.report("implement.diff"), patch)
			got, err := f.hub.TaskDiff(t.Context(), f.task.ID, "")
			if (err != nil) != tt.wantErr || !tt.wantErr && len(got.Patch) != tt.size {
				t.Fatalf("diff of %d bytes, %v; want error %v", len(got.Patch), err, tt.wantErr)
			}
		})
	}
}
