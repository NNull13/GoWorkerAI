package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// checkAdapter names the agent that runs a project check command.
const checkAdapter = "command"

// runCheck runs the project check and then its lint command, while the project
// has a free place for them. A command that exits with an error is a
// *checkError.
func (s *stepRun) runCheck(ctx context.Context) (workflows.StepEvidence, error) {
	release, queued, err := s.holdCheckSlot(ctx)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	defer release()
	started := s.hub.now()
	data, err := s.command(ctx, s.project.Check, s.step.ID)
	if lint := s.project.Lint; err == nil && len(lint.Argv) > 0 {
		_, err = s.command(ctx, lint, s.step.ID+".lint")
		if failed, ok := errors.AsType[*checkError](err); ok {
			failed.lint = true
		} else if err != nil {
			err = fmt.Errorf("lint: %w", err)
		}
	}
	s.stream.check = checkTiming{DurationMS: s.hub.now().Sub(started).Milliseconds(), QueuedMS: queued.Milliseconds()}
	if errors.As(err, new(*checkError)) {
		return workflows.StepEvidence{}, err
	}
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", s.step.ID, err)
	}
	if err := s.capture(ctx, &data); err != nil {
		return workflows.StepEvidence{}, err
	}
	return data, nil
}

// command runs a project command and keeps its output in the log of that name.
func (s *stepRun) command(ctx context.Context, command workflows.Command, name string) (workflows.StepEvidence, error) {
	logs, err := s.logDir()
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	agent, err := s.hub.newAgent(checkAdapter, agents.Options{Argv: command.Argv})
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	logPath := statedir.FreshLog(logs, name)
	result, err := s.stream.run(ctx, agent, agents.Step{Workspace: s.tree.path, LogPath: logPath, Timeout: command.Timeout})
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	logRel, err := s.hub.files.Relative(logPath)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	data := workflows.StepEvidence{Step: s.step.ID, Log: logRel, Output: result.Output}
	if result.ExitCode != 0 {
		data.Output = checks.Excerpt(s.hub.checkBody(logRel), process.Clip(result.Output, process.OutputLimit))
		return workflows.StepEvidence{}, &checkError{StepEvidence: data, ExitCode: result.ExitCode}
	}
	return data, nil
}

// holdCheckSlot waits for a free check slot of the task's project and returns
// how long it waited, zero when a slot was free. A task that has to wait records
// check_queued and stays running: the wait is not a failure and uses no fix
// attempt. A paused hub changes nothing, because tasks that already run finish.
func (s *stepRun) holdCheckSlot(ctx context.Context) (func(), time.Duration, error) {
	var waitStart time.Time
	release, err := s.hub.checkSlots.Acquire(ctx, s.task.Project, s.project.Check.MaxParallel, func() error {
		waitStart = s.hub.now()
		return s.record(ctx, tasks.CheckQueued, s.stream.index, struct {
			Step string `json:"step"`
		}{s.step.ID})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("step %s: wait for a check slot: %w", s.step.ID, err)
	}
	if waitStart.IsZero() {
		return release, 0, nil
	}
	// A wait shorter than a millisecond still counts, so queued_ms is present
	// exactly when check_queued was recorded.
	return release, max(s.hub.now().Sub(waitStart), time.Millisecond), nil
}

// checkTiming is how long a check took: the check command plus check.lint, and
// the wait for a check slot when there was one.
type checkTiming struct {
	DurationMS int64 `json:"duration_ms"`
	QueuedMS   int64 `json:"queued_ms,omitempty"`
}

// checkError is a project command that exited with an error.
type checkError struct {
	workflows.StepEvidence
	checkTiming
	ExitCode    int                          `json:"exit_code"`
	Failures    []workflows.CheckTestFailure `json:"failures,omitempty"`
	ScopeResult string                       `json:"scope_result"`
	parsed      bool
	lint        bool
}

func (e *checkError) Error() string {
	return fmt.Sprintf("check_failed: step %s failed with exit status %d; see %s\n%s", e.Step, e.ExitCode, e.Log, e.Output)
}

// checkBody returns what the check printed, from its log.
func (h *Hub) checkBody(rel string) string {
	_, body, _ := strings.Cut(h.files.ReadLog(rel), "\n---\n")
	return body
}
