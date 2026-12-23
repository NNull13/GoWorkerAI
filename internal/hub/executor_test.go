//go:build unix

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type funcAgent func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error)

func (f funcAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return f(ctx, step, sink)
}

func openCapTestTask(t *testing.T) (*sqlite.Store, *Hub, tasks.Task) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return db, New(Deps{Store: db, StateDir: t.TempDir()}), task
}

func TestStepOutputDefaultMaxOutputBytes(t *testing.T) {
	var s stepOutput
	if got := s.outputLimit(); got != 4<<20 {
		t.Fatalf("default outputLimit() = %d, want %d", got, 4<<20)
	}
}

func TestStepOutputCapStopsStorageAndCancels(t *testing.T) {
	db, h, task := openCapTestTask(t)
	logPath := filepath.Join(t.TempDir(), "step.log")
	if err := os.WriteFile(logPath, []byte("header\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const limit = 100
	var canceled bool
	var cause error
	agent := funcAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
		sink(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("a", 60)})
		sink(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("b", 60)})
		select {
		case <-ctx.Done():
			canceled = true
			cause = context.Cause(ctx)
		default:
			t.Error("expected context to be canceled when output cap was exceeded")
		}
		sink(agents.Event{Kind: agents.EventMessage, Text: "after-cap"})
		sink(agents.Event{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 7, TokensOut: 3}})
		return agents.Result{ExitCode: -1}, ctx.Err()
	})

	stream := stepOutput{
		attempt:        &attemptOutput{hub: h, task: task},
		id:             "implement",
		index:          0,
		maxOutputBytes: limit,
	}
	_, err := stream.run(context.Background(), agent, agents.Step{LogPath: logPath})
	want := fmt.Sprintf("output limit reached (%d bytes)", limit)
	if err == nil || err.Error() != want {
		t.Fatalf("run err = %v, want %q", err, want)
	}
	if !canceled || cause == nil || cause.Error() != want {
		t.Fatalf("cancel state: canceled=%v cause=%v, want %q", canceled, cause, want)
	}
	if status := executionFailure(err); status != tasks.Failed {
		t.Fatalf("executionFailure(err) = %s, want %s", status, tasks.Failed)
	}
	if stream.attempt.usage == nil || !stream.attempt.usage.usage.Known || stream.attempt.usage.usage.TokensIn != 7 {
		t.Fatalf("usage event was lost: %+v", stream.attempt.usage)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), want) {
		t.Fatalf("log missing output cap note: %q", string(logBytes))
	}

	events, err := db.Events(context.Background(), task.ID, tasks.AgentMessage)
	if err != nil {
		t.Fatal(err)
	}
	var totalText strings.Builder
	for _, ev := range events {
		var p agentPayload
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatal(err)
		}
		totalText.WriteString(p.Text)
	}
	if totalText.String() != strings.Repeat("a", 60) {
		t.Fatalf("stored message text = %q, want only first 60 bytes before cap", totalText.String())
	}
}

func TestStepOutputCapPreservesErrUncertain(t *testing.T) {
	_, h, task := openCapTestTask(t)
	agent := funcAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
		sink(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("x", 200)})
		return agents.Result{ExitCode: -1}, fmt.Errorf("kill: %w", agents.ErrUncertain)
	})
	stream := stepOutput{
		attempt:        &attemptOutput{hub: h, task: task},
		id:             "implement",
		index:          0,
		maxOutputBytes: 50,
	}
	_, err := stream.run(context.Background(), agent, agents.Step{})
	if !errors.Is(err, agents.ErrUncertain) {
		t.Fatalf("expected ErrUncertain preserved, got %v", err)
	}
	if !strings.Contains(err.Error(), "output limit reached (50 bytes)") {
		t.Fatalf("expected output limit reason in %v", err)
	}
	if status := executionFailure(err); status != tasks.Interrupted {
		t.Fatalf("executionFailure(err) = %s, want %s", status, tasks.Interrupted)
	}
}

func TestOutputCapTerminatesCommandProcess(t *testing.T) {
	db, h, task := openCapTestTask(t)
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	logPath := filepath.Join(dir, "step.log")
	scriptBody := `echo $$ > "$1"; while true; do printf '012345678901234567890123456789012345678901234567890123456789\n'; sleep 0.01; done`
	agent, err := command.New([]string{"sh", "-c", scriptBody, "sh", pidPath})
	if err != nil {
		t.Fatal(err)
	}

	const limit = 256
	stream := stepOutput{
		attempt:        &attemptOutput{hub: h, task: task},
		id:             "implement",
		index:          0,
		maxOutputBytes: limit,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = stream.run(ctx, agent, agents.Step{Workspace: dir, LogPath: logPath, Timeout: 10 * time.Second})
	want := fmt.Sprintf("output limit reached (%d bytes)", limit)
	if err == nil || err.Error() != want {
		t.Fatalf("run err = %v, want %q", err, want)
	}
	if status := executionFailure(err); status != tasks.Failed {
		t.Fatalf("executionFailure(err) = %s, want %s", status, tasks.Failed)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), want) {
		t.Fatalf("log missing output cap note: %q", string(logBytes))
	}

	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", string(pidBytes), err)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("child process %d is still alive after output cap failure", pid)
	}

	events, err := db.Events(context.Background(), task.ID, tasks.AgentMessage)
	if err != nil {
		t.Fatal(err)
	}
	var storedBytes int
	for _, ev := range events {
		var p agentPayload
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatal(err)
		}
		storedBytes += len(p.Text)
	}
	if storedBytes > limit {
		t.Fatalf("stored message bytes = %d, exceeds limit %d", storedBytes, limit)
	}
}

func TestDeliverySubject(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, inputs, want string
	}{
		{"summary", `{"summary":"  Useful change  \nignore","brief":"Other"}`, "Useful change"},
		{"summary with a carriage return", `{"summary":"\r\nUseful change\rignore"}`, "Useful change"},
		{"no board ID", `{"summary":"Useful change","board_id":"TD-006"}`, "Useful change"},
		{"main text", `{"board_id":"TD-006","summary":" ","issue":"\n Crash on start \nmore","brief":7}`, "Crash on start"},
		{"other text input", `{"board_id":"TD-006","zeta":"z","alpha":"a"}`, "a"},
		{"long", `{"summary":"` + strings.Repeat("é", 80) + `"}`, strings.Repeat("é", 72)},
		{"only a board ID", `{"board_id":"TD-006"}`, "demo: task t_0001"},
		{"no text", `{"summary":42,"board_id":true}`, "demo: task t_0001"},
		{"terminal escape", `{"summary":"Fix \u001b[2J\u001b[31mlogin\u0007"}`, "Fix [2J [31mlogin"},
		{"bidi override", `{"summary":"Add \u202Eevil\u202C admin check"}`, "Add evil admin check"},
		{"NUL byte", `{"summary":"Fix\u0000 the form"}`, "Fix the form"},
		{"only control characters", `{"summary":"\u001b\u0007","issue":"Crash on start"}`, "Crash on start"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := tasks.Task{ID: "t_0001", Workflow: "demo", Inputs: json.RawMessage(tt.inputs)}
			if got := deliverySubject(task); got != tt.want {
				t.Fatalf("deliverySubject = %q, want %q", got, tt.want)
			}
		})
	}
}

type failingRemoveWorkspace struct {
	workspaces.Workspace
	err error
}

func (w failingRemoveWorkspace) Remove(context.Context, string, string) error { return w.err }

// TestCompleteHoldsByCause checks that a cleanup failure of one task holds
// only its project, while an unverified process termination pauses all.
func TestCompleteHoldsByCause(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		status     tasks.Status
		cause      error
		removeErr  error
		wantPaused bool
	}{
		{name: "failed workspace cleanup", status: tasks.Cancelled, removeErr: errors.New("name already taken")},
		{name: "unverified process termination", status: tasks.Interrupted, cause: fmt.Errorf("kill: %w", agents.ErrUncertain), wantPaused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			submitted := map[string]string{}
			for _, project := range []string{"repo", "repo", "other"} {
				task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: project, Signature: testSignature})
				if err != nil {
					t.Fatal(err)
				}
				submitted[task.ID] = project
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h := New(Deps{Store: db, Workspace: failingRemoveWorkspace{err: tt.removeErr}, StateDir: t.TempDir()})
			h.complete(task, "project", tt.status, tt.cause)
			if got, err := db.Get(ctx, task.ID); err != nil || got.Status != tasks.Interrupted {
				t.Fatalf("completed task = %+v, %v", got, err)
			}
			status, err := db.HubStatus(ctx)
			if err != nil || status.Paused != tt.wantPaused || len(status.Held) != 1 || status.Held[0].Project != "repo" {
				t.Fatalf("hub status = %+v, %v", status, err)
			}
			next, err := db.Claim(ctx)
			if tt.wantPaused {
				if !errors.Is(err, storage.ErrPaused) {
					t.Fatalf("claim while paused = %+v, %v", next, err)
				}
				return
			}
			if err != nil || submitted[next.ID] != "other" {
				t.Fatalf("claim beside a held project = %+v, %v", next, err)
			}
		})
	}
}

// fullStore fails to store the end of an attempt while full is positive.
type fullStore struct {
	storage.Store
	full  int
	tried chan struct{}
}

func (s *fullStore) Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, usage ...storage.StepUsage) error {
	s.tried <- struct{}{}
	if s.full != 0 {
		s.full--
		return errors.New("database or disk is full")
	}
	return s.Store.Finish(ctx, id, attempt, status, reason, delivery, usage...)
}

// The outcome of a task is not lost when it cannot be stored at once, as on a
// full disk, and a hub that stops does not wait for it.
func TestCompleteRetriesUntilTheOutcomeIsStored(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		full, tries int
		stop        bool
		want        tasks.Status
	}{
		"space again": {full: 2, tries: 3, want: tasks.Failed},
		"stopping":    {full: -1, tries: 1, stop: true, want: tasks.Running},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			store := &fullStore{Store: db, full: tt.full, tried: make(chan struct{}, tt.tries)}
			h := New(Deps{Store: store, Workspace: failingRemoveWorkspace{}, StateDir: t.TempDir()})
			h.maintenanceEvery = testMaintenanceEvery
			if tt.stop {
				h.maintenanceEvery = time.Hour
				h.stop()
			}
			h.complete(task, "project", tasks.Failed, errors.New("step failed"))
			if got, err := db.Get(ctx, task.ID); err != nil || got.Status != tt.want || len(store.tried) != tt.tries {
				t.Errorf("task = %+v, %v, after %d tries", got, err, len(store.tried))
			}
		})
	}
}
