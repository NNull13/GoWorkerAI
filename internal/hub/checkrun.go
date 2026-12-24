package hub

import (
	"context"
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

// holdCheckSlot waits for a free check slot of the task's project and returns
// how long it waited, zero when a slot was free. A task that has to wait records
// check_queued and stays running: the wait is not a failure and uses no fix
// attempt. A paused hub changes nothing, because tasks that already run finish.
func (h *Hub) holdCheckSlot(ctx context.Context, task tasks.Task, project workflows.Project, step workflows.Step, index int) (func(), time.Duration, error) {
	var waitStart time.Time
	release, err := h.checkSlots.Acquire(ctx, task.Project, project.Check.MaxParallel, func() error {
		waitStart = h.now()
		return h.recordStepObservation(ctx, task, tasks.CheckQueued, index, struct {
			Step string `json:"step"`
		}{step.ID})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("step %s: wait for a check slot: %w", step.ID, err)
	}
	if waitStart.IsZero() {
		return release, 0, nil
	}
	// A wait shorter than a millisecond still counts, so queued_ms is present
	// exactly when check_queued was recorded.
	return release, max(h.now().Sub(waitStart), time.Millisecond), nil
}

// checkTiming is how long a check took: the check command plus check.lint, and
// the wait for a check slot when there was one.
type checkTiming struct {
	DurationMS int64 `json:"duration_ms"`
	QueuedMS   int64 `json:"queued_ms,omitempty"`
}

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

// runLint runs the project lint command after its check passed. A nonzero exit
// is returned as a *checkError that carries the lint log and output.
func (h *Hub) runLint(ctx context.Context, stream *stepOutput, lint workflows.Command, stepID, artifacts, workspace string) error {
	agent, err := h.newAgent(checkAdapter, agents.Options{Argv: lint.Argv})
	if err != nil {
		return err
	}
	logPath := statedir.FreshLog(artifacts, stepID+".lint")
	result, err := stream.run(ctx, agent, agents.Step{Workspace: workspace, LogPath: logPath, Timeout: lint.Timeout})
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	logRel, err := h.files.Relative(logPath)
	if err != nil {
		return err
	}
	evidence := workflows.StepEvidence{Step: stepID, Log: logRel, Output: checks.Excerpt(h.checkBody(logRel), process.Clip(result.Output, process.OutputLimit))}
	return &checkError{StepEvidence: evidence, ExitCode: result.ExitCode, lint: true}
}

// checkBody returns what the check printed, from its log.
func (h *Hub) checkBody(rel string) string {
	_, body, _ := strings.Cut(h.files.ReadLog(rel), "\n---\n")
	return body
}
