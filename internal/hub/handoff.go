package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// reportRecorder keeps the full text of the agent's last message. Adapters
// bound Result.Output to a few KiB, which would cut a handoff.
type reportRecorder struct {
	agents.Agent
	last string
}

func (r *reportRecorder) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return r.Agent.Run(ctx, step, func(ev agents.Event) {
		if ev.Kind == agents.EventMessage {
			r.last = ev.Text
		}
		if sink != nil {
			sink(ev)
		}
	})
}

// extractHandoff returns the validated, canonical handoff of an agent's final
// report. The handoff is the last fenced json block of the report or, without
// one, the whole report if it is a JSON object. An oversized or invalid
// handoff is an error; it is never truncated or repaired.
func extractHandoff(report string, out workflows.Output) (json.RawMessage, error) {
	candidate, ok := lastJSONBlock(report)
	if !ok {
		trimmed := strings.TrimSpace(report)
		if !strings.HasPrefix(trimmed, "{") {
			return nil, errors.New("handoff invalid: the report has no final json block and is not a JSON object")
		}
		candidate = trimmed
	}
	limit := out.Limit()
	if len(candidate) > limit {
		return nil, fmt.Errorf("handoff exceeds %d bytes", limit)
	}
	canonical, err := workflows.ValidateObject("handoff", out.Fields, json.RawMessage(candidate), limit)
	if err != nil {
		var problems workflows.InputErrors
		if errors.As(err, &problems) && len(problems) > 0 {
			return nil, fmt.Errorf("handoff invalid: %s: %s", problems[0].Path, problems[0].Message)
		}
		return nil, fmt.Errorf("handoff invalid: %w", err)
	}
	return canonical, nil
}

// lastJSONBlock returns the body of the last closed fenced block tagged json.
func lastJSONBlock(report string) (string, bool) {
	var (
		last, current []string
		open, found   bool
	)
	for line := range strings.SplitSeq(report, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case !open && trimmed == "```json":
			open, current = true, nil
		case open && trimmed == "```":
			open, found = false, true
			last = current
		case open:
			current = append(current, line)
		}
	}
	return strings.Join(last, "\n"), found
}
