package hub

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestParseLogName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		file      string
		wantStep  string
		wantRound int
		wantOK    bool
	}{
		{"first run", "implement.log", "implement", 1, true},
		{"later round", "implement.2.log", "implement", 2, true},
		{"high round", "implement.12.log", "implement", 12, true},
		{"implicit check", "implement.check.log", "implement.check", 1, true},
		{"lint of a check", "implement.check.lint.2.log", "implement.check.lint", 2, true},
		{"dot with a low number is part of the step", "v1.0.log", "v1.0", 1, true},
		{"not a log", "implement.diff", "", 0, false},
		{"no step", ".log", "", 0, false},
		{"backup suffix", "implement.log.bak", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			step, round, ok := parseLogName(tt.file)
			if step != tt.wantStep || round != tt.wantRound || ok != tt.wantOK {
				t.Fatalf("parseLogName(%q) = %q, %d, %v; want %q, %d, %v", tt.file, step, round, ok, tt.wantStep, tt.wantRound, tt.wantOK)
			}
		})
	}
}

// logFixture is a task with artifacts under a hub whose pinned workflow has
// the agent step "implement" and the check step "test".
type logFixture struct {
	hub  *Hub
	task tasks.Task
	dir  string
	when time.Time
}

func newLogFixture(t *testing.T) *logFixture {
	t.Helper()
	h, db, stateDir := newRetentionHub(t, time.Now())
	h.catalogs.parse = func([]byte, manifest.Adapters) (workflows.Catalog, error) {
		return workflows.Catalog{Workflows: map[string]workflows.Workflow{"demo": {Steps: []workflows.Step{
			{ID: "implement", Kind: workflows.StepAgent},
			{ID: "test", Kind: workflows.StepCheck},
		}}}}, nil
	}
	task := submitTaskInStatus(t, db, tasks.Queued)
	dir := filepath.Join(stateDir, "artifacts", task.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &logFixture{hub: h, task: task, dir: dir, when: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
}

// write creates a file under the task's artifacts, one minute after the last.
func (f *logFixture) write(t *testing.T, rel, content string) {
	t.Helper()
	path := filepath.Join(f.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f.when = f.when.Add(time.Minute)
	if err := os.Chtimes(path, f.when, f.when); err != nil {
		t.Fatal(err)
	}
}

func TestTaskLogsListsInOrderWithKinds(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	f.write(t, "implement.log", "{}\n")
	f.write(t, "test.log", "FAIL\n")
	f.write(t, "test.lint.log", "lint\n")
	f.write(t, ".fix-1/implement.log", "{}{}\n")
	f.write(t, ".fix-1/test.log", "ok\n")
	f.write(t, "implement.2.log", "{}\n")
	f.write(t, "deliver.log", "merged\n")
	f.write(t, "implement.diff", "diff")
	f.write(t, "base", "abc")
	f.write(t, ".fix-x/implement.log", "not a repair directory")
	f.write(t, "nested/implement.log", "not a repair directory")

	logs, err := f.hub.TaskLogs(t.Context(), f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		step          string
		round, repair int
		kind          string
		size          int64
	}
	want := []row{
		{"implement", 1, 0, client.LogAgent, 3},
		{"test", 1, 0, client.LogCheck, 5},
		{"test.lint", 1, 0, client.LogLint, 5},
		{"implement", 1, 1, client.LogAgent, 5},
		{"test", 1, 1, client.LogCheck, 3},
		{"implement", 2, 0, client.LogAgent, 3},
		{"deliver", 1, 0, client.LogDeliver, 7},
	}
	var got []row
	for _, l := range logs {
		got = append(got, row{l.Step, l.Round, l.Repair, l.Kind, l.Size})
		if l.Time.IsZero() {
			t.Errorf("%+v has no time", l)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("logs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("logs[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestTaskLogSelectsTheLog(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	f.write(t, "implement.log", "round one\n")
	f.write(t, "implement.2.log", "round two\n")
	f.write(t, ".fix-1/implement.log", "repair one\n")
	f.write(t, "review.log", "review\n")
	repairs := func(n int) *int { return &n }
	tests := []struct {
		name    string
		opts    client.TaskLogOptions
		want    string
		wantErr error
	}{
		{"latest of the step", client.TaskLogOptions{Step: "implement"}, "repair one\n", nil},
		{"another step", client.TaskLogOptions{Step: "review"}, "review\n", nil},
		{"round one", client.TaskLogOptions{Step: "implement", Round: 1}, "repair one\n", nil},
		{"round two", client.TaskLogOptions{Step: "implement", Round: 2}, "round two\n", nil},
		{"original run, latest round", client.TaskLogOptions{Step: "implement", Repair: repairs(0)}, "round two\n", nil},
		{"original run, first round", client.TaskLogOptions{Step: "implement", Round: 1, Repair: repairs(0)}, "round one\n", nil},
		{"first repair", client.TaskLogOptions{Step: "implement", Repair: repairs(1)}, "repair one\n", nil},
		{"missing round", client.TaskLogOptions{Step: "implement", Round: 3}, "", storage.ErrNotFound},
		{"missing repair", client.TaskLogOptions{Step: "implement", Repair: repairs(2)}, "", storage.ErrNotFound},
		{"unknown step", client.TaskLogOptions{Step: "nope"}, "", storage.ErrNotFound},
		{"a path is not a step", client.TaskLogOptions{Step: "../implement"}, "", storage.ErrNotFound},
		{"a file name is not a step", client.TaskLogOptions{Step: "implement.log"}, "", storage.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := f.hub.TaskLog(t.Context(), f.task.ID, tt.opts)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if got.Text != tt.want || got.Truncated {
				t.Fatalf("log = %q (truncated %v), want %q", got.Text, got.Truncated, tt.want)
			}
		})
	}
}

func TestTaskLogTailCutsAtALine(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	const content = "aaaa\nbbbb\ncccc\n" // lines start at 0, 5 and 10; 15 bytes
	f.write(t, "implement.log", content)
	f.write(t, "one-line.log", strings.Repeat("x", 30))
	f.write(t, "accents.log", strings.Repeat("é", 10)) // two bytes each
	big := strings.Repeat(strings.Repeat("y", 99)+"\n", 1000)
	// The last 64 KiB of big start inside a line; the cut keeps whole lines.
	bigWant := big[len(big)-(client.MaxLogTail/100)*100:]
	f.write(t, "big.log", big)
	tests := []struct {
		name          string
		step          string
		tail          int
		want          string
		wantTruncated bool
	}{
		{"whole file", "implement", 15, content, false},
		{"more than the file", "implement", 4096, content, false},
		{"window starts on a line", "implement", 10, "bbbb\ncccc\n", true},
		{"window starts inside a line", "implement", 11, "bbbb\ncccc\n", true},
		{"window ends of one line", "implement", 5, "cccc\n", true},
		{"window inside the last line", "implement", 3, "", true},
		{"one byte", "implement", 1, "", true},
		{"a line longer than the window", "one-line", 10, strings.Repeat("x", 10), true},
		{"a long line is cut on a character start", "accents", 5, "éé", true},
		{"default bound", "big", 0, bigWant, true},
		{"bound caps the tail", "big", 10 * client.MaxLogTail, bigWant, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := f.hub.TaskLog(t.Context(), f.task.ID, client.TaskLogOptions{Step: tt.step, Tail: tt.tail})
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != tt.want || got.Truncated != tt.wantTruncated {
				t.Fatalf("text = %q (truncated %v), want %q (truncated %v)", got.Text, got.Truncated, tt.want, tt.wantTruncated)
			}
			if len(got.Text) > client.MaxLogTail {
				t.Fatalf("returned %d bytes, over the %d byte bound", len(got.Text), client.MaxLogTail)
			}
		})
	}
}

func TestTaskLogLatestIgnoresFileTimes(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	// The files are older in the order of the rounds, as after a restore.
	f.write(t, "implement.2.log", "round two\n")
	f.write(t, ".fix-1/implement.log", "repair one\n")
	f.write(t, "implement.log", "round one\n")
	got, err := f.hub.TaskLog(t.Context(), f.task.ID, client.TaskLogOptions{Step: "implement"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "repair one\n" {
		t.Fatalf("text = %q, want the latest repair", got.Text)
	}
}

func TestTaskLogNeverReadsOutsideTheTask(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	secret := filepath.Join(t.TempDir(), "secret.log")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(f.dir), "t_other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "implement.log"), []byte("other task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.write(t, "implement.log", "own\n")
	for name, target := range map[string]string{
		"link-file.log":  secret,
		"link-other.log": filepath.Join(other, "implement.log"),
	} {
		if err := os.Symlink(target, filepath.Join(f.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, filepath.Join(f.dir, ".fix-1")); err != nil {
		t.Fatal(err)
	}
	logs, err := f.hub.TaskLogs(t.Context(), f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0].Step != "implement" || logs[0].Repair != 0 {
		t.Fatalf("logs = %+v, want only the task's own implement log", logs)
	}
	for _, step := range []string{"link-file", "link-other", "../t_other/implement", "/etc/passwd", secret} {
		if _, err := f.hub.TaskLog(t.Context(), f.task.ID, client.TaskLogOptions{Step: step}); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("step %q: error = %v, want not found", step, err)
		}
	}
	repair := 1
	if _, err := f.hub.TaskLog(t.Context(), f.task.ID, client.TaskLogOptions{Step: "implement", Repair: &repair}); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("a repair directory that is a link: error = %v, want not found", err)
	}
	if _, _, err := readLogTail(filepath.Join(f.dir, "link-file.log"), 100); err == nil {
		t.Error("readLogTail followed a symbolic link")
	}
}

func TestTaskLogPrunedAndUnknown(t *testing.T) {
	t.Parallel()
	f := newLogFixture(t)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	logs, err := f.hub.TaskLogs(t.Context(), f.task.ID)
	if err != nil || len(logs) != 0 {
		t.Fatalf("pruned task logs = %+v, %v; want none", logs, err)
	}
	if _, err := f.hub.TaskLog(t.Context(), f.task.ID, client.TaskLogOptions{Step: "implement"}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("pruned log error = %v, want not found", err)
	}
	if _, _, err := readLogTail(filepath.Join(f.dir, "implement.log"), 100); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a log removed after the listing: error = %v, want not exist", err)
	}
	if _, err := f.hub.TaskLogs(t.Context(), "t_9999"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("unknown task error = %v, want not found", err)
	}
}
