package execution_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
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

func gatedHub(t *testing.T, checkParallel string, exit int, clock *hubtest.Clock) (*hub.Hub, storage.Store, gatedCheck) {
	t.Helper()
	db := hubtest.OpenStore(t)
	gate := gatedCheck{started: make(chan struct{}, 4), release: make(chan struct{}, 4), exit: exit}
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.StubWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), Now: clock.Now,
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			switch name {
			case agents.Fake:
				return fake.New(fake.Config{Message: "implemented"}), nil
			case checks.Adapter:
				return gate, nil
			}
			return nil, fmt.Errorf("unexpected agent %q", name)
		},
	})
	hubtest.StartHub(t, h)
	cfg := strings.Replace(hubtest.RunConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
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
func checkTimings(t *testing.T, db storage.Reader, kind tasks.EventKind, ids []string) []output.CheckTiming {
	t.Helper()
	var timings []output.CheckTiming
	for _, id := range ids {
		events, err := db.Events(t.Context(), id, kind)
		if err != nil || len(events) != 1 {
			t.Fatalf("%s events = %d, %v, want 1", kind, len(events), err)
		}
		var timing output.CheckTiming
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
		want          []output.CheckTiming
	}{
		{"default of one", "", 0, 1, tasks.AwaitingApproval, tasks.CheckPassed, []output.CheckTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
		{"explicit one", `,"max_parallel":1`, 0, 1, tasks.AwaitingApproval, tasks.CheckPassed, []output.CheckTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
		{"two at once", `,"max_parallel":2`, 0, 0, tasks.AwaitingApproval, tasks.CheckPassed, []output.CheckTiming{{DurationMS: 25}, {DurationMS: 25}}},
		{"failed checks", "", 1, 1, tasks.Failed, tasks.CheckFailed, []output.CheckTiming{{DurationMS: 25}, {DurationMS: 30, QueuedMS: 25}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &hubtest.Clock{At: time.Unix(1000, 0)}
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
				for deadline := time.Now().Add(hubtest.Wait); queuedChecks(t, db, ids) < tt.wantQueued; time.Sleep(5 * time.Millisecond) {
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
				task := hubtest.WaitForStatus(t, db, id, tt.status)
				failed, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
				if tt.exit == 0 && (err != nil || len(failed) != 0) {
					t.Fatalf("check_failed events = %d, %v: waiting must not fail the check", len(failed), err)
				}
			}
			if got := queuedChecks(t, db, ids); got != tt.wantQueued {
				t.Fatalf("check_queued events = %d, want %d", got, tt.wantQueued)
			}
			got := checkTimings(t, db, tt.kind, ids)
			slices.SortFunc(got, func(a, b output.CheckTiming) int { return cmp.Compare(a.DurationMS, b.DurationMS) })
			if !slices.Equal(got, tt.want) {
				t.Fatalf("check timings = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCheckLint(t *testing.T) {
	tests := []struct {
		name       string
		checkExit  int
		lintExit   int
		status     tasks.Status
		wantLints  int32
		wantFailed int
	}{
		{"lint passes", 0, 0, tasks.AwaitingApproval, 1, 0},
		{"lint fails and the repair fails again", 0, 1, tasks.Failed, 2, 2},
		{"lint is skipped when the check fails", 1, 1, tasks.Failed, 0, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			var lintRuns atomic.Int32
			// Every reading of the clock moves it 10 ms, so a check that reads it
			// before and after running has a positive duration without sleeping.
			var ticks atomic.Int64
			h := hub.New(hub.Deps{
				Store: db, Workspace: hubtest.StubWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
				Now: func() time.Time { return time.Unix(1000, 0).Add(time.Duration(ticks.Add(1)) * 10 * time.Millisecond) },
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checks.Adapter && slices.Equal(options.Argv, []string{"go", "test", "./..."}):
						return fake.New(fake.Config{Message: "tests output", ExitCode: tt.checkExit}), nil
					case name == checks.Adapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						lintRuns.Add(1)
						return fake.New(fake.Config{Message: "lint output", ExitCode: tt.lintExit}), nil
					}
					return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
				},
			})
			hubtest.StartHub(t, h)
			cfg := strings.Replace(hubtest.RunConfig, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["go","test","./..."],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			task = hubtest.WaitForStatus(t, db, task.ID, tt.status)
			if got := lintRuns.Load(); got != tt.wantLints {
				t.Fatalf("lint ran %d times, want %d", got, tt.wantLints)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
			if err != nil || len(events) != tt.wantFailed {
				t.Fatalf("check_failed events = %d, %v, want %d", len(events), err, tt.wantFailed)
			}
			for _, event := range events {
				var failure execution.CheckError
				if err := json.Unmarshal(event.Data, &failure); err != nil {
					t.Fatal(err)
				}
				if failure.DurationMS <= 0 || failure.QueuedMS != 0 {
					t.Fatalf("check timing = %d ms run, %d ms queued, want a run time and no wait", failure.DurationMS, failure.QueuedMS)
				}
				if tt.checkExit == 0 && (failure.ScopeResult != checks.ScopeIn || !strings.Contains(failure.Output, "lint output")) {
					t.Fatalf("lint failure = %+v, want in-scope lint output", failure)
				}
			}
			if tt.status == tasks.Failed && tt.checkExit == 0 && !strings.Contains(task.Reason, "lint output") {
				t.Fatalf("failed reason = %q, want the lint output", task.Reason)
			}
		})
	}
}

// tickingAgent moves the clock by a fixed step each time it runs, so a check
// has an exact duration without sleeping.
type tickingAgent struct {
	agents.Agent
	clock *hubtest.Clock
	step  time.Duration
}

func (a tickingAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.clock.Advance(a.step)
	return a.Agent.Run(ctx, step, sink)
}

func TestCheckDurationIncludesLint(t *testing.T) {
	tests := []struct {
		name     string
		lint     bool
		lintExit int
		status   tasks.Status
		kind     tasks.EventKind
		want     int64
	}{
		{"check command only", false, 0, tasks.AwaitingApproval, tasks.CheckPassed, 20},
		{"check command and lint", true, 0, tasks.AwaitingApproval, tasks.CheckPassed, 27},
		{"failed lint", true, 1, tasks.Failed, tasks.CheckFailed, 27},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			clock := &hubtest.Clock{At: time.Unix(1000, 0)}
			h := hub.New(hub.Deps{
				Store: db, Workspace: hubtest.StubWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), Now: clock.Now,
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checks.Adapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						return tickingAgent{fake.New(fake.Config{Message: "lint output", ExitCode: tt.lintExit}), clock, 7 * time.Millisecond}, nil
					case name == checks.Adapter:
						return tickingAgent{fake.New(fake.Config{Message: "tests output"}), clock, 20 * time.Millisecond}, nil
					}
					return nil, fmt.Errorf("unexpected agent %q", name)
				},
			})
			hubtest.StartHub(t, h)
			cfg := hubtest.RunConfig
			if tt.lint {
				cfg = strings.Replace(cfg, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["fake-check"],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			}
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tt.status)
			got := checkTimings(t, db, tt.kind, []string{task.ID})
			if want := []output.CheckTiming{{DurationMS: tt.want}}; !slices.Equal(got, want) {
				t.Fatalf("check timings = %+v, want %+v", got, want)
			}
		})
	}
}

// printingAgent is a command that prints output and ends with exit. Unlike the
// fake agent, it writes what it prints to the log.
type printingAgent struct {
	output string
	exit   int
}

func (a printingAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	log := fmt.Sprintf("adapter: command\n---\n%s\n---\nstatus: exit status %d\n", a.output, a.exit)
	err := os.WriteFile(step.LogPath, []byte(log), 0o600)
	return agents.Result{Output: process.Clip(a.output, process.OutputLimit), ExitCode: a.exit}, err
}

func TestFailedCheckKeepsTheLinesThatReportTheFailure(t *testing.T) {
	const failing = "--- FAIL: TestApply (0.25s)\n    main_test.go:1177: revision stayed\n"
	long := failing + strings.Repeat("{\"manifest\":\"/tmp/goworker.yaml\"}\n", 300)
	tests := []struct {
		name                string
		checkExit, lintExit int
		checkMessage        string
		lintMessage         string
	}{
		{"check", 1, 0, long, "lint output"},
		{"lint", 0, 1, "tests output", long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{
				Store: db, Workspace: hubtest.StubWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checks.Adapter && slices.Equal(options.Argv, []string{"go", "test", "./..."}):
						return printingAgent{tt.checkMessage, tt.checkExit}, nil
					case name == checks.Adapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						return printingAgent{tt.lintMessage, tt.lintExit}, nil
					}
					return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
				},
			})
			hubtest.StartHub(t, h)
			cfg := strings.Replace(hubtest.RunConfig, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["go","test","./..."],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			task = hubtest.WaitForStatus(t, db, task.ID, tasks.Failed)
			want := "Lines that report a failure:\n" + failing
			if !strings.Contains(task.Reason, want) || !strings.Contains(task.Reason, "\nEnd of the output:\n") {
				t.Errorf("reason = %q, want the failure lines first and then the end", task.Reason)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
			if err != nil || len(events) != 1 {
				t.Fatalf("check_failed events = %d, %v, want 1", len(events), err)
			}
			var failure execution.CheckError
			if err := json.Unmarshal(events[0].Data, &failure); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(failure.Output, want) || len(failure.Output) > process.OutputLimit {
				t.Errorf("output of %d bytes = %q, want the failure lines first within the limit", len(failure.Output), failure.Output)
			}
		})
	}
}
