package retention

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const autoPruneConfig = `{"apiVersion":"goworker/v1",%s
	"projects":{"sandbox":{"root":"/sandbox"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["sandbox"],"steps":[{"id":"implement","type":"agent","profile":"agent"}]}}}`

// newAutoPruner returns a pruner on a fake clock whose active revision holds the
// given manifest fragment, such as `"retention":{"max_age":"1h"},`.
func newAutoPruner(t *testing.T, clock *fakeClock, fragment string) (*Pruner, *sqlite.Store, string) {
	t.Helper()
	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cat, snapshot, err := manifest.ParseSnapshot([]byte(strings.Replace(autoPruneConfig, "%s", fragment, 1)), manifest.Adapters{{Name: "fake"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Publish(t.Context(), "none", snapshot, storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	limits := func(context.Context) (workflows.Retention, error) { return cat.Retention, nil }
	return &Pruner{Files: statedir.New(stateDir, ""), Store: db, Now: clock.Now, Limits: limits}, db, stateDir
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestAutoRunsAfterStartAndEveryDay(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	artifact := func(name string) string { return filepath.Join(stateDir, "artifacts", task.ID, name) }
	old := func(name string) {
		writeArtifactFile(t, stateDir, task.ID, name, []byte("data"), clock.Now().Add(-2*time.Hour))
	}
	old("first.log")
	first, second := artifact("first.log"), artifact("second.log")
	logs := captureLog(t)

	steps := []struct {
		name    string
		advance time.Duration
		before  func()
		gone    []string
		kept    []string
		logged  int
	}{
		{name: "first call only schedules", kept: []string{first}},
		{name: "just before the delay", advance: firstDelay - time.Second, kept: []string{first}},
		{name: "after the delay", advance: time.Second, gone: []string{first}, logged: 1},
		{name: "nothing is due again", advance: interval - time.Second, before: func() { old("second.log") }, kept: []string{second}, logged: 1},
		{name: "a day after the run", advance: time.Second, gone: []string{second}, logged: 2},
		{name: "nothing left to remove", advance: interval, logged: 2},
	}
	for _, tt := range steps {
		t.Run(tt.name, func(t *testing.T) {
			clock.Advance(tt.advance)
			if tt.before != nil {
				tt.before()
			}
			p.auto(t.Context())
			for _, file := range tt.gone {
				if exists(file) {
					t.Errorf("%s still exists", filepath.Base(file))
				}
			}
			for _, file := range tt.kept {
				if !exists(file) {
					t.Errorf("%s was removed", filepath.Base(file))
				}
			}
			if got := strings.Count(logs.String(), "\n"); got != tt.logged {
				t.Errorf("log lines = %d, want %d: %q", got, tt.logged, logs.String())
			}
		})
	}
}

func TestAutoRetentionLimits(t *testing.T) {
	tests := []struct {
		name     string
		fragment string
		age      time.Duration
		want     bool // the artifact is removed
	}{
		{"default age removes old data", "", 31 * 24 * time.Hour, true},
		{"default age keeps recent data", "", 29 * 24 * time.Hour, false},
		{"configured age", `"retention":{"max_age":"1h"},`, 2 * time.Hour, true},
		{"age zero leaves the default budget", `"retention":{"max_age":"0s"},`, 400 * 24 * time.Hour, false},
		{"byte budget alone", `"retention":{"max_age":"0s","max_bytes":1},`, time.Hour, true},
		{"both zero never prunes", `"retention":{"max_age":"0s","max_bytes":0},`, 400 * 24 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, tt.fragment)
			task := submitTaskInStatus(t, db, tasks.Failed)
			path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("data"), clock.Now().Add(-tt.age))
			p.auto(t.Context())
			clock.Advance(firstDelay)
			p.auto(t.Context())
			if got := !exists(path); got != tt.want {
				t.Fatalf("removed = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestAutoKeepsProtectedData(t *testing.T) {
	protected := []tasks.Status{tasks.Queued, tasks.Running, tasks.Cancelling, tasks.AwaitingApproval, tasks.Ready, tasks.Paused, tasks.Interrupted}
	for _, status := range protected {
		t.Run(string(status), func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h","max_bytes":1},`)
			task := submitTaskInStatus(t, db, status)
			path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("protected"), clock.Now().Add(-1000*time.Hour))
			orphan, _ := writeArtifactFile(t, stateDir, "t_9999", "orphan.log", []byte("orphan"), clock.Now().Add(-1000*time.Hour))
			logs := captureLog(t)
			p.auto(t.Context())
			clock.Advance(firstDelay)
			p.auto(t.Context())
			if !exists(path) || !exists(orphan) || logs.Len() != 0 {
				t.Fatalf("protected data touched: task file %t, orphan %t, log %q", exists(path), exists(orphan), logs)
			}
		})
	}
}

func TestAutoKeepsPartialWorkOfFailedTasks(t *testing.T) {
	tests := []struct {
		name   string
		manual bool
		want   bool // the partial work is removed
	}{
		{"automatic run", false, false},
		{"manual prune", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
			task := submitTaskInStatus(t, db, tasks.Failed)
			age := clock.Now().Add(-100 * time.Hour)
			partial, _ := writeArtifactFile(t, stateDir, task.ID, statedir.PartialWork, []byte("diff"), age)
			stepLog, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("log"), age)
			if tt.manual {
				if _, err := p.Prune(t.Context(), Options{OlderThan: time.Hour}); err != nil {
					t.Fatal(err)
				}
			} else {
				p.auto(t.Context())
				clock.Advance(firstDelay)
				p.auto(t.Context())
			}
			if got := !exists(partial); got != tt.want {
				t.Errorf("partial work removed = %t, want %t", got, tt.want)
			}
			if exists(stepLog) {
				t.Error("step log was kept")
			}
		})
	}
}

// blockingStore holds the first read of task statuses, which every prune
// makes under the prune lock, until release closes. entered holds one signal, so
// a read that comes before the test listens is not missed.
type blockingStore struct {
	Store
	entered chan struct{}
	release chan struct{}
}

func (s *blockingStore) TaskStatuses(ctx context.Context) (map[string]tasks.Status, error) {
	select {
	case s.entered <- struct{}{}:
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
	}
	return s.Store.TaskStatuses(ctx)
}

func TestAutoWaitsForManualPrune(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("data"), clock.Now().Add(-2*time.Hour))
	store := &blockingStore{Store: p.Store, entered: make(chan struct{}, 1), release: make(chan struct{})}
	p.Store = store

	p.auto(t.Context())
	clock.Advance(firstDelay)
	manual := make(chan error, 1)
	go func() {
		_, err := p.Prune(t.Context(), Options{DryRun: true})
		manual <- err
	}()
	<-store.entered
	p.auto(t.Context())
	if !exists(path) {
		t.Fatal("automatic prune ran during a manual prune")
	}
	close(store.release)
	if err := <-manual; err != nil {
		t.Fatal(err)
	}
	// The skipped pass is still due, so the next call runs it.
	p.auto(t.Context())
	if exists(path) {
		t.Fatal("automatic prune did not run after the manual prune")
	}
}

func TestAutoWithoutActiveConfigStaysDue(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p := &Pruner{Now: clock.Now, Limits: func(context.Context) (workflows.Retention, error) {
		return workflows.Retention{}, storage.ErrNotFound
	}}
	p.auto(t.Context())
	scheduled := p.next
	clock.Advance(firstDelay + time.Hour)
	p.auto(t.Context())
	if !p.next.Equal(scheduled) {
		t.Fatalf("next = %s, want it to stay at %s until a configuration is active", p.next, scheduled)
	}
}

func TestAutoRecoversWhenTheClockGoesBack(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	p.auto(t.Context())
	clock.Advance(firstDelay)
	p.auto(t.Context())

	// The clock is corrected a year back.
	clock.Advance(-365 * 24 * time.Hour)
	path, _ := writeArtifactFile(t, stateDir, task.ID, "late.log", []byte("data"), clock.Now().Add(-2*time.Hour))
	p.auto(t.Context())
	if exists(path) {
		t.Fatal("automatic prune waited for the old clock to come round again")
	}
}
