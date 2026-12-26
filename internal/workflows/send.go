package workflows

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MaxSendItems bounds the number of objects in a list handoff.
const MaxSendItems = 50

// Send describes one workflow step. Unset Wait means to wait for the children.
type Send struct {
	Workflow  string `json:"workflow"`
	Project   string `json:"project,omitempty"`
	ForEach   string `json:"for_each,omitempty"`
	Wait      *bool  `json:"wait,omitempty"`
	OnFailure string `json:"on_failure,omitempty"`
}

// Waits reports whether the step waits for the tasks to finish.
func (s Send) Waits() bool { return s.Wait == nil || *s.Wait }

// Canonical returns s with its defaults left out, so that writing one down
// changes nothing.
func (s Send) Canonical() Send {
	if s.Waits() {
		s.Wait = nil
	}
	if s.OnFailure == "stop" {
		s.OnFailure = ""
	}
	return s
}

// Output declares the results that later steps can read.
func (s Send) Output() *Output {
	fields := []Input{{Name: "total", Type: InputInteger}, {Name: "tasks", Type: InputList, MaxItems: MaxSendItems}}
	if s.Waits() {
		fields = append(fields, Input{Name: "succeeded", Type: InputInteger}, Input{Name: "failed", Type: InputInteger}, Input{Name: "ok", Type: InputBoolean})
		if s.ForEach == "" {
			for _, name := range []string{"task", "status", "branch", "result"} {
				fields = append(fields, Input{Name: name, Type: InputString, MaxBytes: MaxToolAnswer})
			}
		}
	}
	return &Output{Fields: fields, MaxBytes: MaxToolAnswer}
}

// SendInputs resolves all requests using the parent declaration for implicit
// inputs and the active target declaration for validation.
func (s Step) SendInputs(parent, target Workflow, task, project string, inputs json.RawMessage, prior map[string]StepEvidence) ([]json.RawMessage, error) {
	var fromTask map[string]json.RawMessage
	if err := json.Unmarshal(inputs, &fromTask); err != nil {
		return nil, fmt.Errorf("read task inputs: %w", err)
	}
	items := []map[string]json.RawMessage{nil}
	if s.Send.ForEach != "" {
		raw := handoffField(s.Send.ForEach, prior)
		if len(raw) == 0 {
			return nil, nil
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("read %s: %w", s.Send.ForEach, err)
		}
		if items == nil || len(items) > MaxSendItems {
			return nil, fmt.Errorf("%s must be an array of up to %d objects", s.Send.ForEach, MaxSendItems)
		}
	}
	batch := make([]json.RawMessage, 0, len(items))
	for i, item := range items {
		values := make(map[string]json.RawMessage, len(target.Inputs))
		for name, value := range s.With {
			raw := value.Fixed
			if raw == nil {
				if field, ok := strings.CutPrefix(value.From, "item."); ok && s.Send.ForEach != "" {
					raw = item[field]
				} else {
					raw = lookUp(value.From, task, project, fromTask, prior)
				}
			}
			if raw != nil {
				values[name] = raw
			}
		}
		for _, field := range target.Inputs {
			if _, explicit := s.With[field.Name]; explicit {
				continue
			}
			if slices.ContainsFunc(parent.Inputs, func(in Input) bool { return in.Name == field.Name && in.Type == field.Type }) && fromTask[field.Name] != nil {
				values[field.Name] = fromTask[field.Name]
			}
		}
		raw, err := json.Marshal(values)
		if err != nil {
			return nil, err
		}
		raw, err = target.ValidateInputs(raw)
		if err != nil {
			return nil, fmt.Errorf("workflow %s item %d: %w", target.ID, i+1, err)
		}
		batch = append(batch, raw)
	}
	return batch, nil
}
