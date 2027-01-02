package evidence

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// LastAnswer reads the last completed agent answer. Child results can include
// later messages from steps that did not complete. Parallel branches can also
// hand back a tool, action, or workflow result through their join.
func (h History) LastAnswer(ctx context.Context, task tasks.Task, flow workflows.Workflow, includeMessages bool) (string, error) {
	kinds := []tasks.EventKind{tasks.StepCompleted, tasks.FixAttemptCompleted}
	if includeMessages {
		kinds = append(kinds, tasks.AgentMessage)
	}
	events, err := h.Store.Events(ctx, task.ID, kinds...)
	if err != nil {
		return "", err
	}
	parallel := tasks.IsParallelWorkflow(task.Workflow)
	for _, event := range slices.Backward(events) {
		if event.Step < 0 || event.Step >= len(flow.Steps) {
			continue
		}
		kind := flow.Steps[event.Step].Kind
		handsBack := kind == workflows.StepWorkflow || kind == workflows.StepTool || kind == workflows.StepAction
		if kind != workflows.StepAgent && (!parallel || !handsBack) {
			continue
		}
		if event.Kind == tasks.AgentMessage {
			var message struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(event.Data, &message); err != nil {
				return "", fmt.Errorf("decode agent message: %w", err)
			}
			if message.Text != "" {
				return message.Text, nil
			}
			continue
		}
		var step workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &step); err != nil {
			return "", fmt.Errorf("decode %s evidence: %w", event.Kind, err)
		}
		if kind == workflows.StepAgent {
			if err := h.RecoverReply(ctx, task.ID, event, kind, &step); err != nil {
				return "", err
			}
		}
		return step.Answer(), nil
	}
	return "", nil
}

// RecoverReply separates the reply from pre-reply-field evidence in memory.
// The stored event and any approval based on it keep their original bytes.
func (h History) RecoverReply(ctx context.Context, id string, event tasks.Event, kind workflows.StepKind, step *workflows.StepEvidence) error {
	if step.Reply != nil || step.Handoff || step.Output == "" {
		return nil
	}
	switch kind {
	case workflows.StepCheck:
		reply, err := h.commandReply(ctx, id, event, step.Output)
		step.Reply = &reply
		return err
	case workflows.StepAgent:
	default:
		return nil
	}
	usage, err := h.Store.TaskSteps(ctx, id)
	if err != nil {
		return err
	}
	for _, run := range slices.Backward(usage) {
		if run.Step != event.Step || run.StepID != step.Step || run.StartedAt.After(event.At) {
			continue
		}
		var reply string
		switch run.Provider {
		case "claude":
			reply = successReply(step.Output, "[claude] result: success\n")
		case "codex":
			reply = successReply(step.Output, "[codex] turn.completed\n")
		case "antigravity":
			reply, err = h.antigravityReply(ctx, id, event, step.Output)
		default:
			return nil
		}
		step.Reply = &reply
		return err
	}
	return nil
}

func successReply(summary, adapterStatus string) string {
	// Completed steps have a zero exit code. A reaped command may still have
	// descendants that needed to be signaled.
	trailer := adapterStatus + "[status] exit status 0"
	for _, end := range []string{trailer, trailer + "; group processes outlived the leader and were signaled"} {
		if summary == end {
			return ""
		}
		if reply, ok := strings.CutSuffix(summary, "\n"+end); ok {
			return reply
		}
	}
	return summary
}

func (h History) commandReply(ctx context.Context, id string, completed tasks.Event, summary string) (string, error) {
	text := successReply(summary, "")
	const stderr = "\n[stderr]\n"
	if strings.HasPrefix(text, "[stderr]\n") || strings.Contains(text, stderr) {
		// A command can also write the stderr label to stdout. The
		// persisted stdout messages can identify the original boundary.
		if reply, err := h.matchMessage(ctx, id, completed, text, stderr, true); reply != "" || err != nil {
			return reply, err
		}
		if strings.HasPrefix(text, "[stderr]\n") {
			return "", nil
		}
		text, _, _ = strings.Cut(text, stderr)
	}
	return text, nil
}

func (h History) antigravityReply(ctx context.Context, id string, completed tasks.Event, summary string) (string, error) {
	// The old adapter separated the reply from stderr with a blank line.
	// With multiple possible separators, look for a matching agent message.
	first := strings.Index(summary, "\n\n")
	if first < 0 {
		return "", nil
	}
	clipped := len(summary) >= process.OutputLimit-3 && strings.HasPrefix(summary, "…")
	if !clipped && !strings.Contains(summary[first+1:], "\n\n") {
		return process.Clip(summary[:first], process.TailLimit), nil
	}
	reply, err := h.matchMessage(ctx, id, completed, summary, "\n\n", false)
	// With pruned or clipped messages the old boundary may be unknowable.
	return process.Clip(reply, process.TailLimit), err
}

func (h History) matchMessage(ctx context.Context, id string, completed tasks.Event, summary, delimiter string, whole bool) (string, error) {
	events, err := h.Store.Events(ctx, id, tasks.AgentMessage, tasks.StepCompleted, tasks.FixAttemptCompleted)
	if err != nil {
		return "", err
	}
	for _, event := range slices.Backward(events) {
		if event.Seq >= completed.Seq || event.Step != completed.Step {
			continue
		}
		if event.Kind != tasks.AgentMessage {
			break
		}
		var data struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return "", err
		}
		if whole && data.Text == summary {
			return summary, nil
		}
		for end := strings.LastIndex(summary, delimiter); end > 0; end = strings.LastIndex(summary[:end+len(delimiter)-1], delimiter) {
			if reply := summary[:end]; data.Text == reply || strings.HasSuffix(data.Text, "\n"+reply) {
				return reply, nil
			}
		}
	}
	return "", nil
}
