package workflows

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
)

// Value is what an input of a tool step receives: From names something of the
// task, or Fixed is always the same.
type Value struct {
	From  string          `json:"from,omitempty"`
	Fixed json.RawMessage `json:"value,omitempty"`
}

// Names of what every task has, for a Value.
const (
	TaskID      = "task.id"
	TaskProject = "task.project"
)

// Fields that a tool step hands over when it goes on after a failure.
const (
	FieldOK    = "ok"
	FieldError = "error"
)

// MaxToolAnswer bounds what a tool step hands over.
const MaxToolAnswer = 64 << 10

// ToolByName returns a tool of the catalog.
func (c Catalog) ToolByName(name string) (Tool, bool) {
	for _, t := range c.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// ToolValue returns what an input receives. One that the step does not name
// takes the input of the task with the same name.
func (s Step) ToolValue(input string) Value {
	if value, named := s.With[input]; named {
		return value
	}
	return Value{From: InputField + input}
}

// MissingError names a value that a step needs and nothing gave.
type MissingError struct{ Field, From string }

func (e *MissingError) Error() string {
	return e.Field + " has no value: nothing gave " + e.From
}

// ToolInput gathers what a tool step gives to its tool. With a *MissingError it
// also returns the values that it has.
func (s Step) ToolInput(tool Tool, task, project string, inputs json.RawMessage, prior map[string]StepEvidence) (json.RawMessage, error) {
	given := make(map[string]json.RawMessage, len(tool.Inputs))
	var fromTask map[string]json.RawMessage
	if len(inputs) > 0 {
		if err := json.Unmarshal(inputs, &fromTask); err != nil {
			return nil, fmt.Errorf("read the data of the task: %w", err)
		}
	}
	var missing error
	for _, field := range tool.Inputs {
		value := s.ToolValue(field.Name)
		raw := value.Fixed
		if raw == nil {
			raw = lookUp(value.From, task, project, fromTask, prior)
		}
		if raw = bytes.TrimSpace(raw); len(raw) == 0 || string(raw) == "null" {
			if field.Optional {
				continue
			}
			if missing == nil {
				missing = &MissingError{Field: field.Name, From: value.From}
			}
			continue
		}
		if field.Type == functions.Text && raw[0] != '"' {
			raw, _ = json.Marshal(string(raw))
		}
		if tool.Kind == "mail" && field.Name == "to" {
			// A mail takes a list, and a step gives one text with commas.
			raw, _ = json.Marshal(strings.FieldsFunc(jsonText(raw), func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }))
		}
		given[field.Name] = raw
	}
	data, err := json.Marshal(given)
	return data, errors.Join(err, missing)
}

func jsonText(raw json.RawMessage) string {
	var text string
	_ = json.Unmarshal(raw, &text) // The caller made it a text.
	return text
}

func lookUp(from, task, project string, inputs map[string]json.RawMessage, prior map[string]StepEvidence) json.RawMessage {
	text := func(s string) json.RawMessage {
		data, _ := json.Marshal(s)
		return data
	}
	switch from {
	case TaskID:
		return text(task)
	case TaskProject:
		return text(project)
	}
	if name, ok := strings.CutPrefix(from, InputField); ok {
		return inputs[name]
	}
	if whole, ok := prior[from]; ok {
		return text(whole.Answer())
	}
	return handoffField(from, prior)
}

func handoffField(from string, prior map[string]StepEvidence) json.RawMessage {
	step, name, _ := CutStepField(from)
	var fields map[string]json.RawMessage
	if data, ok := prior[step]; ok && data.Handoff && json.Unmarshal([]byte(data.Output), &fields) == nil {
		return fields[name]
	}
	return nil
}

// ToolOutput declares what a step with the tool hands over.
func ToolOutput(t Tool, goOn bool) *Output {
	out := &Output{MaxBytes: MaxToolAnswer}
	if goOn {
		out.Fields = append(out.Fields, Input{Name: FieldOK, Type: InputBoolean, Required: true}, Input{Name: FieldError, Type: InputString, MaxBytes: MaxToolAnswer})
	}
	for _, f := range t.Outputs {
		in := Input{Name: f.Name, Type: InputType(f.Type), Required: !f.Optional && !goOn}
		if in.Type == InputString {
			in.MaxBytes = MaxToolAnswer
		}
		out.Fields = append(out.Fields, in)
	}
	return out
}

// ToolAnswer checks what the tool returned, or says that it failed.
func (s Step) ToolAnswer(answer json.RawMessage, failure error) (json.RawMessage, error) {
	if s.GoOn {
		fields := map[string]json.RawMessage{}
		if failure != nil {
			fields[FieldError], _ = json.Marshal(failure.Error())
		} else if err := json.Unmarshal(answer, &fields); err != nil {
			return nil, err
		}
		fields[FieldOK] = json.RawMessage(strconv.FormatBool(failure == nil))
		answer, _ = json.Marshal(fields)
	}
	return s.Output.ValidateAnswer("answer", answer)
}
