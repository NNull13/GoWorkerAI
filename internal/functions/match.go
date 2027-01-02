package functions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// Outcome is what one run of a function did.
type Outcome struct {
	Output map[string]json.RawMessage `json:"output,omitempty"`
	// Error is what the function returned, or how it ended.
	Error string `json:"error,omitempty"`
	// Late says that it took too long, so nobody knows all that it did.
	Late bool `json:"late,omitempty"`
	// Uncertain says that it may have acted before it failed.
	Uncertain bool `json:"uncertain,omitempty"`
	// Sent are the requests of a rehearsal, which nobody received.
	Sent []Sent `json:"sent,omitempty"`
	// Log is what it printed.
	Log string `json:"log,omitempty"`
}

// Sent is a request that a rehearsal answered.
type Sent struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	Body   string `json:"body,omitempty"`
}

// Mismatch is a field that did not come out as an example says.
type Mismatch struct {
	Field string `json:"field,omitempty"`
	Got   string `json:"got"`
}

// Codes of what is wrong in an example.
const (
	UnknownField = "unknown"
	WrongType    = "type"
	NoValue      = "no_value"
	NoKey        = "no_key"
)

// ExampleError is what is wrong in one field of an example, or the key that has
// no value.
type ExampleError struct{ Code, Field, Message string }

func (e *ExampleError) Error() string { return e.Message }

func wrongField(code, field, format string, args ...any) error {
	return &ExampleError{Code: code, Field: field, Message: fmt.Sprintf(format, args...)}
}

// Validate says what is wrong in an example before anything runs.
func (e Example) Validate(d Description) error {
	for name, value := range e.Input {
		i := slices.IndexFunc(d.Inputs, func(f Field) bool { return f.Name == name })
		if i < 0 {
			return wrongField(UnknownField, name, "the code has no input %q", name)
		}
		if !Holds(d.Inputs[i].Type, value) {
			return wrongField(WrongType, name, "the input %q is not %s", name, d.Inputs[i].Type)
		}
	}
	for _, f := range d.Inputs {
		if _, ok := e.Input[f.Name]; !ok && !f.Optional {
			return wrongField(NoValue, f.Name, "the input %q is missing", f.Name)
		}
	}
	if e.Fails {
		return nil
	}
	for name, expect := range e.Output {
		i := slices.IndexFunc(d.Outputs, func(f Field) bool { return f.Name == name })
		switch {
		case i < 0:
			return wrongField(UnknownField, name, "the code has no output %q", name)
		case expect.Is == Any:
		case expect.Is != Exactly && expect.Is != Contains:
			return wrongField(WrongType, name, "the output %q must be compared with exactly, contains or any", name)
		case expect.Is == Contains && d.Outputs[i].Type != Text:
			return wrongField(WrongType, name, "the output %q is not text, so it cannot contain something", name)
		case !Holds(d.Outputs[i].Type, expect.Value):
			return wrongField(WrongType, name, "the output %q is not %s", name, d.Outputs[i].Type)
		}
	}
	return nil
}

// Compare returns what came out in another way than the example says.
func (e Example) Compare(got Outcome) []Mismatch {
	if e.Fails {
		if got.Error == "" {
			out, _ := json.Marshal(got.Output)
			return []Mismatch{{Got: string(out)}}
		}
		if !strings.Contains(strings.ToLower(got.Error), strings.ToLower(e.Error)) {
			return []Mismatch{{Got: got.Error}}
		}
		return nil
	}
	if got.Error != "" {
		return []Mismatch{{Got: got.Error}}
	}
	var wrong []Mismatch
	for name, expect := range e.Output {
		if !expect.met(got.Output[name]) {
			wrong = append(wrong, Mismatch{Field: name, Got: string(got.Output[name])})
		}
	}
	slices.SortFunc(wrong, func(a, b Mismatch) int { return strings.Compare(a.Field, b.Field) })
	return wrong
}

func (e Expect) met(got json.RawMessage) bool {
	if len(got) == 0 {
		return false
	}
	switch e.Is {
	case Any:
		return true
	case Contains:
		var whole, part string
		return json.Unmarshal(got, &whole) == nil && json.Unmarshal(e.Value, &part) == nil && strings.Contains(whole, part)
	}
	if a, b := numberOf(got), numberOf(e.Value); a != nil && b != nil {
		return a.Cmp(b) == 0
	}
	var a, b any
	return json.Unmarshal(got, &a) == nil && json.Unmarshal(e.Value, &b) == nil && a == b
}

// Holds reports whether a JSON value is of the type of a field.
func Holds(kind string, value json.RawMessage) bool {
	value = bytes.TrimSpace(value)
	if len(value) == 0 {
		return false
	}
	switch kind {
	case Text:
		return value[0] == '"' && json.Valid(value)
	case Boolean:
		return string(value) == "true" || string(value) == "false"
	}
	n := numberOf(value)
	return n != nil && (kind == Decimal || n.IsInt())
}

// numberOf reads a JSON number without losing digits, or returns nil. An exponent
// that would take a lot of memory is not a number here.
func numberOf(value json.RawMessage) *big.Rat {
	value = bytes.TrimSpace(value)
	if len(value) == 0 || len(value) > 64 || value[0] != '-' && (value[0] < '0' || value[0] > '9') || !json.Valid(value) || bytes.ContainsAny(value, "eE") {
		return nil
	}
	n, _ := new(big.Rat).SetString(string(value))
	return n
}
