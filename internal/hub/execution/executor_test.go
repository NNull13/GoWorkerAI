package execution_test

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
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestStepOutputDefaultMaxOutputBytes(t *testing.T) {
	var s output.Step
	if got := s.OutputLimit(); got != 4<<20 {
		t.Fatalf("default outputLimit() = %d, want %d", got, 4<<20)
	}
}

func TestStepOutputCapStopsStorageAndCancels(t *testing.T) {
	db, h, task := hubtest.OpenCapTestTask(t)
	logPath := filepath.Join(t.TempDir(), "step.log")
	if err := os.WriteFile(logPath, []byte("header\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const limit = 100
	var canceled bool
	var cause error
	agent := hubtest.FuncAgent(func(ctx context.Context, _ agents.Step, sink func(agents.Event)) (agents.Result, error) {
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

	stream := output.Step{
		Attempt:        &output.Attempt{Recorder: h.Runner.Recorder, Task: task},
		ID:             "implement",
		Index:          0,
		MaxOutputBytes: limit,
	}
	_, err := stream.Run(context.Background(), agent, agents.Step{LogPath: logPath})
	want := fmt.Sprintf("output limit reached (%d bytes)", limit)
	if err == nil || err.Error() != want {
		t.Fatalf("run err = %v, want %q", err, want)
	}
	if !canceled || cause == nil || cause.Error() != want {
		t.Fatalf("cancel state: canceled=%v cause=%v, want %q", canceled, cause, want)
	}
	if status := execution.FailureStatus(err); status != tasks.Failed {
		t.Fatalf("executionFailure(err) = %s, want %s", status, tasks.Failed)
	}
	if stream.Attempt.Usage == nil || !stream.Attempt.Usage.Usage.Known || stream.Attempt.Usage.Usage.TokensIn != 7 {
		t.Fatalf("usage event was lost: %+v", stream.Attempt.Usage)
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
		var p output.Payload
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
	_, h, task := hubtest.OpenCapTestTask(t)
	agent := hubtest.FuncAgent(func(_ context.Context, _ agents.Step, sink func(agents.Event)) (agents.Result, error) {
		sink(agents.Event{Kind: agents.EventMessage, Text: strings.Repeat("x", 200)})
		return agents.Result{ExitCode: -1}, fmt.Errorf("kill: %w", agents.ErrUncertain)
	})
	stream := output.Step{
		Attempt:        &output.Attempt{Recorder: h.Runner.Recorder, Task: task},
		ID:             "implement",
		Index:          0,
		MaxOutputBytes: 50,
	}
	_, err := stream.Run(context.Background(), agent, agents.Step{})
	if !errors.Is(err, agents.ErrUncertain) {
		t.Fatalf("expected ErrUncertain preserved, got %v", err)
	}
	if !strings.Contains(err.Error(), "output limit reached (50 bytes)") {
		t.Fatalf("expected output limit reason in %v", err)
	}
	if status := execution.FailureStatus(err); status != tasks.Interrupted {
		t.Fatalf("executionFailure(err) = %s, want %s", status, tasks.Interrupted)
	}
}

func TestOutputCapTerminatesCommandProcess(t *testing.T) {
	db, h, task := hubtest.OpenCapTestTask(t)
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	logPath := filepath.Join(dir, "step.log")
	scriptBody := `echo $$ > "$1"; while true; do printf '012345678901234567890123456789012345678901234567890123456789\n'; sleep 0.01; done`
	agent, err := command.New([]string{"sh", "-c", scriptBody, "sh", pidPath})
	if err != nil {
		t.Fatal(err)
	}

	const limit = 256
	stream := output.Step{
		Attempt:        &output.Attempt{Recorder: h.Runner.Recorder, Task: task},
		ID:             "implement",
		Index:          0,
		MaxOutputBytes: limit,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = stream.Run(ctx, agent, agents.Step{Workspace: dir, LogPath: logPath, Timeout: 10 * time.Second})
	want := fmt.Sprintf("output limit reached (%d bytes)", limit)
	if err == nil || err.Error() != want {
		t.Fatalf("run err = %v, want %q", err, want)
	}
	if status := execution.FailureStatus(err); status != tasks.Failed {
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
		var p output.Payload
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatal(err)
		}
		storedBytes += len(p.Text)
	}
	if storedBytes > limit {
		t.Fatalf("stored message bytes = %d, exceeds limit %d", storedBytes, limit)
	}
}
