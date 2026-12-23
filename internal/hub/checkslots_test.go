package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// gatedCheck is a check command that reports its start and then blocks until
// the test lets it finish.
type gatedCheck struct {
	started chan struct{}
	release chan struct{}
	exit    int
}

func (g gatedCheck) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	g.started <- struct{}{}
	select {
	case <-g.release:
	case <-ctx.Done():
		return agents.Result{}, context.Cause(ctx)
	}
	return fake.New(fake.Config{Message: "tests passed", ExitCode: g.exit}).Run(ctx, step, sink)
}

func gatedHub(t *testing.T, checkParallel string, exit int, clock *testClock) (*Hub, storage.Store, gatedCheck) {
	t.Helper()
	db := openTestStore(t)
	gate := gatedCheck{started: make(chan struct{}, 4), release: make(chan struct{}, 4), exit: exit}
	h := New(Deps{
		Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(), Now: clock.Now,
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			switch name {
			case agents.Fake:
				return fake.New(fake.Config{Message: "implemented"}), nil
			case checkAdapter:
				return gate, nil
			}
			return nil, fmt.Errorf("unexpected agent %q", name)
		},
	})
	startHub(t, h)
	cfg := strings.Replace(runConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
	cfg = strings.Replace(cfg, `"root":"/repo","check":{"argv":["fake-check"]`, `"root":"/repo","max_parallel":2,"check":{"argv":["fake-check"]`+checkParallel, 1)
	if _, err := h.Publish(t.Context(), []byte(cfg), "none", true); err != nil {
		t.Fatal(err)
	}
	return h, db, gate
}

func receive(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// queuedChecks counts the check_queued events of the tasks.
func queuedChecks(t *testing.T, db storage.Reader, ids []string) int {
	t.Helper()
	total := 0
	for _, id := range ids {
		events, err := db.Events(t.Context(), id, tasks.CheckQueued)
		if err != nil {
			t.Fatal(err)
		}
		total += len(events)
	}
	return total
}

// checkTimings reads duration_ms and queued_ms of each task's event of the
// given kind, in the order of ids.
func checkTimings(t *testing.T, db storage.Reader, kind tasks.EventKind, ids []string) []checkTiming {
	t.Helper()
	var timings []checkTiming
	for _, id := range ids {
		events, err := db.Events(t.Context(), id, kind)
		if err != nil || len(events) != 1 {
			t.Fatalf("%s events = %d, %v, want 1", kind, len(events), err)
		}
		var timing checkTiming
		if err = json.Unmarshal(events[0].Data, &timing); err != nil {
			t.Fatal(err)
		}
		timings = append(timings, timing)
	}
	return timings
}

func TestCheckWaitsForProjectSlot(t *testing.T) {
	const (
		firstRun  = 25 * time.Millisecond
		secondRun = 30 * time.Millisecond
	)
	tests := []struct {
		name          string
		checkParallel string
		exit          int
		wantQueued    int
		status        tasks.Status
		kind          tasks.EventKind
		want          []checkTiming
	}{
		{"default of one", "", 0, 1, tasks.AwaitingApproval, tasks.CheckPassed, []checkTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
		{"explicit one", `,"max_parallel":1`, 0, 1, tasks.AwaitingApproval, tasks.CheckPassed, []checkTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
		{"two at once", `,"max_parallel":2`, 0, 0, tasks.AwaitingApproval, tasks.CheckPassed, []checkTiming{{DurationMS: 25}, {DurationMS: 25}}},
		{"failed checks", "", 1, 1, tasks.Failed, tasks.CheckFailed, []checkTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &testClock{now: time.Unix(1000, 0)}
			h, db, gate := gatedHub(t, tt.checkParallel, tt.exit, clock)
			var ids []string
			for range 2 {
				task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, task.ID)
			}
			receive(t, gate.started, "the first check")
			if tt.wantQueued == 0 {
				receive(t, gate.started, "the second check")
				clock.Advance(firstRun)
				gate.release <- struct{}{}
			} else {
				// The event is written before the wait begins. Once it exists the
				// second check holds no slot and cannot start until a release.
				for deadline := time.Now().Add(testWait); queuedChecks(t, db, ids) < tt.wantQueued; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("no check_queued event")
					}
				}
				select {
				case <-gate.started:
					t.Fatal("second check started while the first held the only slot")
				default:
				}
				clock.Advance(firstRun)
				gate.release <- struct{}{}
				receive(t, gate.started, "the second check after the first finished")
				clock.Advance(secondRun)
			}
			gate.release <- struct{}{}
			for _, id := range ids {
				task := waitForStatus(t, db, id, tt.status)
				failed, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
				if tt.exit == 0 && (err != nil || len(failed) != 0) {
					t.Fatalf("check_failed events = %d, %v: waiting must not fail the check", len(failed), err)
				}
			}
			if got := queuedChecks(t, db, ids); got != tt.wantQueued {
				t.Fatalf("check_queued events = %d, want %d", got, tt.wantQueued)
			}
			got := checkTimings(t, db, tt.kind, ids)
			slices.SortFunc(got, func(a, b checkTiming) int { return cmp.Compare(a.DurationMS, b.DurationMS) })
			if !slices.Equal(got, tt.want) {
				t.Fatalf("check timings = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCheckSlotsAcquire(t *testing.T) {
	var slots checkSlots
	queued := func() error { return errors.New("must not queue") }
	first, err := slots.acquire(t.Context(), "repo", 2, queued)
	if err != nil {
		t.Fatal(err)
	}
	second, err := slots.acquire(t.Context(), "repo", 2, queued)
	if err != nil {
		t.Fatal(err)
	}
	other, err := slots.acquire(t.Context(), "other", 1, queued)
	if err != nil {
		t.Fatalf("another project shares no slots: %v", err)
	}
	other()

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	waiting := make(chan struct{})
	var cancelErr error
	wg.Go(func() {
		_, cancelErr = slots.acquire(ctx, "repo", 2, func() error { close(waiting); return nil })
	})
	<-waiting
	cancel()
	wg.Wait()
	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("cancelled wait = %v, want context.Canceled", cancelErr)
	}

	granted := make(chan struct{})
	waiting = make(chan struct{})
	wg.Go(func() {
		release, err := slots.acquire(t.Context(), "repo", 2, func() error { close(waiting); return nil })
		if err == nil {
			release()
		}
		close(granted)
	})
	<-waiting
	first()
	<-granted
	second()
}
