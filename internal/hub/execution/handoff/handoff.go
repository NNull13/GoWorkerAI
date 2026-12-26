// Package handoff reads the structured answer at the end of an agent's report.
package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Recorder keeps in Last the full text of the agent's last message. Adapters
// bound Result.Output to a few KiB, which would cut a handoff.
type Recorder struct {
	agents.Agent
	Last string
}

func (r *Recorder) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return r.Agent.Run(ctx, step, func(ev agents.Event) {
		if ev.Kind == agents.EventMessage {
			r.Last = ev.Text
		}
		if sink != nil {
			sink(ev)
		}
	})
}

// InvalidError says why the answer of an agent does not fit its step.
type InvalidError struct{ problem string }

func (e *InvalidError) Error() string { return "handoff invalid: " + e.problem }

// Invalid returns an InvalidError with the problem of an answer.
func Invalid(problem string) error { return &InvalidError{problem: problem} }

// candidateOf returns the report's handoff text: the last fenced json
// block or, without one, the whole report if it is a JSON object. The byte
// limit applies before anything parses the text.
func candidateOf(report string, out workflows.Output) (string, error) {
	candidate, ok := lastJSONBlock(report)
	if !ok {
		trimmed := strings.TrimSpace(report)
		if !strings.HasPrefix(trimmed, "{") {
			return "", Invalid("the report has no final json block and is not a JSON object")
		}
		candidate = trimmed
	}
	if limit := out.Limit(); len(candidate) > limit {
		return "", fmt.Errorf("handoff exceeds %d bytes", limit)
	}
	return candidate, nil
}

// strictStatusOnly reports whether candidate is exactly {"status":"incomplete"}.
// It parses strictly: a duplicate key or trailing data is never a status-only
// object, so the full handoff validation reports it instead.
func strictStatusOnly(candidate string) bool {
	d := json.NewDecoder(strings.NewReader(candidate))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	keys, incomplete := 0, false
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
		keys++
		incomplete = name == "status" && string(value) == `"incomplete"`
	}
	if _, err := d.Token(); err != nil {
		return false
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return false
	}
	return keys == 1 && incomplete
}

// BareIncomplete applies the handoff byte limit and strict
// parsing before it reports a bare {"status":"incomplete"} handoff. A report
// that is not one is left to the full handoff validation.
func BareIncomplete(report string, out workflows.Output) (bool, error) {
	if _, ok := lastJSONBlock(report); !ok && !strings.HasPrefix(strings.TrimSpace(report), "{") {
		return false, nil
	}
	candidate, err := candidateOf(report, out)
	if err != nil {
		return false, err
	}
	return strictStatusOnly(candidate), nil
}

// Extract returns the validated, canonical handoff of an agent's final report.
// The handoff is the last fenced json block of the report or, without one, the
// whole report if it is a JSON object. An oversized or invalid handoff is an
// error; it is never truncated or changed.
//
// Profiles that may continue set completion. Then exactly {"status":"incomplete"} reports unfinished work and
// returns no handoff, and so does a handoff that is valid under the step's
// schema with status "incomplete". Every other report must be a complete
// handoff whose status is done.
func Extract(report string, out workflows.Output, completion bool) (handoff json.RawMessage, incomplete bool, err error) {
	candidate, err := candidateOf(report, out)
	if err != nil {
		return nil, false, err
	}
	if completion && strictStatusOnly(candidate) {
		return nil, true, nil
	}
	canonical, err := workflows.ValidateObject("handoff", out.Fields, json.RawMessage(candidate), out.Limit())
	if err != nil {
		var problems workflows.InputErrors
		if errors.As(err, &problems) && len(problems) > 0 {
			return nil, false, Invalid(problems[0].Path + ": " + problems[0].Message)
		}
		return nil, false, Invalid(err.Error())
	}
	if completion {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(canonical, &fields)
		switch string(fields["status"]) {
		case `"incomplete"`:
			return nil, true, nil
		case `"done"`:
		default:
			return nil, false, Invalid(`handoff.status: must be "done" with a complete handoff`)
		}
	}
	return canonical, false, nil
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

// Incomplete reports whether a valid handoff has status "incomplete".
func Incomplete(handoff json.RawMessage) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(handoff, &fields) == nil && string(fields["status"]) == `"incomplete"`
}
