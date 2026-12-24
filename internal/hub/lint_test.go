package hub

import (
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
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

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
			db := openTestStore(t)
			var lintRuns atomic.Int32
			// Every reading of the clock moves it 10 ms, so a check that reads it
			// before and after running has a positive duration without sleeping.
			var ticks atomic.Int64
			h := New(Deps{
				Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(),
				Now: func() time.Time { return time.Unix(1000, 0).Add(time.Duration(ticks.Add(1)) * 10 * time.Millisecond) },
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"go", "test", "./..."}):
						return fake.New(fake.Config{Message: "tests output", ExitCode: tt.checkExit}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						lintRuns.Add(1)
						return fake.New(fake.Config{Message: "lint output", ExitCode: tt.lintExit}), nil
					}
					return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
				},
			})
			startHub(t, h)
			cfg := strings.Replace(runConfig, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["go","test","./..."],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			task = waitForStatus(t, db, task.ID, tt.status)
			if got := lintRuns.Load(); got != tt.wantLints {
				t.Fatalf("lint ran %d times, want %d", got, tt.wantLints)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
			if err != nil || len(events) != tt.wantFailed {
				t.Fatalf("check_failed events = %d, %v, want %d", len(events), err, tt.wantFailed)
			}
			for _, event := range events {
				var failure checkError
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
	clock *testClock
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
			db := openTestStore(t)
			clock := &testClock{now: time.Unix(1000, 0)}
			h := New(Deps{
				Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(), Now: clock.Now,
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						return tickingAgent{fake.New(fake.Config{Message: "lint output", ExitCode: tt.lintExit}), clock, 7 * time.Millisecond}, nil
					case name == checkAdapter:
						return tickingAgent{fake.New(fake.Config{Message: "tests output"}), clock, 20 * time.Millisecond}, nil
					}
					return nil, fmt.Errorf("unexpected agent %q", name)
				},
			})
			startHub(t, h)
			cfg := runConfig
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
			waitForStatus(t, db, task.ID, tt.status)
			got := checkTimings(t, db, tt.kind, []string{task.ID})
			if want := []checkTiming{{DurationMS: tt.want}}; !slices.Equal(got, want) {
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
			db := openTestStore(t)
			h := New(Deps{
				Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(),
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"go", "test", "./..."}):
						return printingAgent{tt.checkMessage, tt.checkExit}, nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						return printingAgent{tt.lintMessage, tt.lintExit}, nil
					}
					return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
				},
			})
			startHub(t, h)
			cfg := strings.Replace(runConfig, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["go","test","./..."],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			task = waitForStatus(t, db, task.ID, tasks.Failed)
			want := "Lines that report a failure:\n" + failing
			if !strings.Contains(task.Reason, want) || !strings.Contains(task.Reason, "\nEnd of the output:\n") {
				t.Errorf("reason = %q, want the failure lines first and then the end", task.Reason)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
			if err != nil || len(events) != 1 {
				t.Fatalf("check_failed events = %d, %v, want 1", len(events), err)
			}
			var failure checkError
			if err := json.Unmarshal(events[0].Data, &failure); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(failure.Output, want) || len(failure.Output) > process.OutputLimit {
				t.Errorf("output of %d bytes = %q, want the failure lines first within the limit", len(failure.Output), failure.Output)
			}
		})
	}
}
