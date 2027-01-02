package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// runTool uses the tool of the step once. What it returns is the answer of the
// step, which later steps and decisions read like the one of an agent.
func (s *StepRun) runTool(ctx context.Context) (workflows.StepEvidence, error) {
	step := s.Step
	tool, ok := s.Cfg.ToolByName(step.Tool)
	if !ok {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: there is no tool %q", step.ID, step.Tool)
	}
	input, err := step.ToolInput(tool, s.task.ID, s.task.Project, s.task.Inputs, s.evidence.Latest)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	callCtx := ctx
	if tool.Acts() {
		// It is never repeated on its own: a second mail is worse than asking.
		if s.evidence.Started == step.ID {
			return workflows.StepEvidence{}, fmt.Errorf("step %s: %s was in use when the work stopped, so it may have acted already: %w", step.ID, tool.Name, agents.ErrUncertain)
		}
		start := evidence.ActionStart{Step: step.ID, Tool: tool.Name}
		callCtx, start.Destination = s.Runner.Sessions.Destination(ctx, s.task, tool.Name, input)
		if err := s.recordStart(ctx, s.Stream.Index, start, input); err != nil {
			return workflows.StepEvidence{}, err
		}
	}
	result, failure := s.Runner.Sessions.UseTool(callCtx, s.task, tool.Name, input)
	if err := ctx.Err(); err != nil {
		return workflows.StepEvidence{}, err
	}
	logs, err := s.logDir()
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	logPath := statedir.FreshLog(logs, step.ID)
	if err := writeToolLog(logPath, tool.Name, input, result.Output, failure); err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	data := workflows.StepEvidence{Step: step.ID, Handoff: true}
	if data.Log, err = s.Runner.Files.Relative(logPath); err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	if tool.Acts() && errors.Is(failure, tools.ErrTimeout) {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %s did not end in time, so it may have acted; see %s: %w", step.ID, tool.Name, data.Log, agents.ErrUncertain)
	}
	if failure == nil && (tool.Kind == "mail" || tool.Kind == "webhook") {
		failure = refused(result.Output)
	}
	if failure == nil && result.Truncated {
		failure = fmt.Errorf("it returned more than %d KiB", workflows.MaxToolAnswer>>10)
		if tool.Acts() {
			failure = fmt.Errorf("%w: %w", tools.ErrUncertain, failure)
		}
	}
	if tool.Acts() && errors.Is(failure, tools.ErrUncertain) {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %s: %w; see %s: %w", step.ID, tool.Name, failure, data.Log, agents.ErrUncertain)
	}
	if failure != nil && !step.GoOn {
		return workflows.StepEvidence{}, fmt.Errorf("tool_failed: step %s: %w; see %s", step.ID, failure, data.Log)
	}
	output := json.RawMessage(result.Output)
	if len(tool.Outputs) == 0 {
		output = json.RawMessage("{}")
	}
	answer, err := step.ToolAnswer(output, failure)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("tool_failed: step %s: %w; see %s", step.ID, err, data.Log)
	}
	if tool.Acts() {
		s.toolOutcome = &evidence.ActionEnd{Name: tool.Name, Result: "done"}
		if failure != nil {
			s.toolOutcome.Result = "failed"
		}
	}
	data.Output = string(answer)
	err = s.capture(ctx, &data)
	return data, err
}

// refused returns why a mail or a webhook was not sent. An agent reads it in the answer.
func refused(answer []byte) error {
	var message struct {
		Sent  bool   `json:"sent"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &message); err != nil || message.Sent {
		return err
	}
	return errors.New(message.Error)
}

// writeToolLog keeps what the tool received and what it gave back.
func writeToolLog(path, tool string, input, output []byte, failure error) error {
	var text bytes.Buffer
	fmt.Fprintf(&text, "%s\n%s\n---\n", tool, input)
	if failure != nil {
		fmt.Fprintln(&text, failure)
	} else {
		text.Write(append(output, '\n'))
	}
	return os.WriteFile(path, text.Bytes(), 0o600)
}
