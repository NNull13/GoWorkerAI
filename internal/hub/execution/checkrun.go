package execution

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// runCheck runs the project check and then its lint command, while the project
// has a free place for them. A command that exits with an error is a
// *CheckError.
func (s *StepRun) runCheck(ctx context.Context) (workflows.StepEvidence, error) {
	release, queued, err := s.holdCheckSlot(ctx)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	defer release()
	started := s.Runner.Now()
	data, err := s.command(ctx, s.project.Check, s.Step.ID)
	if lint := s.project.Lint; err == nil && len(lint.Argv) > 0 {
		_, err = s.command(ctx, lint, s.Step.ID+".lint")
		if failed, ok := errors.AsType[*CheckError](err); ok {
			failed.lint = true
		} else if err != nil {
			err = fmt.Errorf("lint: %w", err)
		}
	}
	s.Stream.Check = output.CheckTiming{DurationMS: s.Runner.Now().Sub(started).Milliseconds(), QueuedMS: queued.Milliseconds()}
	if errors.As(err, new(*CheckError)) {
		return workflows.StepEvidence{}, err
	}
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", s.Step.ID, err)
	}
	if err := s.capture(ctx, &data); err != nil {
		return workflows.StepEvidence{}, err
	}
	return data, nil
}

// command runs a project command and keeps its output in the log of that name.
func (s *StepRun) command(ctx context.Context, command workflows.Command, name string) (workflows.StepEvidence, error) {
	logs, err := s.logDir()
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	agent, err := s.Runner.NewAgent(checks.Adapter, agents.Options{Argv: command.Argv})
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	cache, release, err := s.Runner.Caches.UseForChecks(ctx, s.task.Project)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	defer release()
	logPath := statedir.FreshLog(logs, name)
	result, err := s.Stream.Run(ctx, agent, agents.Step{Workspace: s.Tree.Path, LogPath: logPath, Timeout: command.Timeout, BuildCache: cache})
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	logRel, err := s.Runner.Files.Relative(logPath)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	data := workflows.StepEvidence{Step: s.Step.ID, Log: logRel, Output: result.Output}
	if result.ExitCode != 0 {
		data.Output = checks.Excerpt(s.Runner.CheckBody(logRel), process.Clip(result.Output, process.OutputLimit))
		return workflows.StepEvidence{}, &CheckError{StepEvidence: data, ExitCode: result.ExitCode}
	}
	data.Reply = &result.Message
	return data, nil
}

// holdCheckSlot waits for a free check slot of the task's project and returns
// how long it waited, zero when a slot was free. A task that has to wait records
// check_queued and stays running: the wait is not a failure and uses no fix
// attempt. A paused hub changes nothing, because tasks that already run finish.
func (s *StepRun) holdCheckSlot(ctx context.Context) (func(), time.Duration, error) {
	var waitStart time.Time
	release, err := s.Runner.CheckSlots.Acquire(ctx, s.task.Project, s.project.Check.MaxParallel, func() error {
		waitStart = s.Runner.Now()
		return s.record(ctx, tasks.CheckQueued, s.Stream.Index, struct {
			Step string `json:"step"`
		}{s.Step.ID})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("step %s: wait for a check slot: %w", s.Step.ID, err)
	}
	if waitStart.IsZero() {
		return release, 0, nil
	}
	// A wait shorter than a millisecond still counts, so queued_ms is present
	// exactly when check_queued was recorded.
	return release, max(s.Runner.Now().Sub(waitStart), time.Millisecond), nil
}

// CheckError is a project command that exited with an error.
type CheckError struct {
	workflows.StepEvidence
	output.CheckTiming
	ExitCode    int                          `json:"exit_code"`
	Failures    []workflows.CheckTestFailure `json:"failures,omitempty"`
	ScopeResult string                       `json:"scope_result"`
	Parsed      bool
	lint        bool
}

func (e *CheckError) Error() string {
	return fmt.Sprintf("check_failed: step %s failed with exit status %d; see %s\n%s", e.Step, e.ExitCode, e.Log, e.Output)
}

// CheckBody returns what the check printed, from its log.
func (h *Runner) CheckBody(rel string) string {
	_, body, _ := strings.Cut(h.Files.ReadLog(rel), "\n---\n")
	return body
}
