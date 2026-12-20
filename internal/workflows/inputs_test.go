package workflows

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateInputsNormalizes(t *testing.T) {
	w := inputWorkflow()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"sorted and compact", ` { "priority": 2, "issue": "a <b> & c", "dry_run": false } `,
			`{"dry_run":false,"issue":"a <b> & c","priority":2}`},
		{"escapes decoded", `{"issue":"\u00e9\n","mode":"safe"}`, "{\"issue\":\"é\\n\",\"mode\":\"safe\"}"},
		{"max_bytes counts bytes", `{"issue":"` + strings.Repeat("é", 16) + `"}`, `{"issue":"` + strings.Repeat("é", 16) + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := w.ValidateInputs(json.RawMessage(tt.in))
			if err != nil {
				t.Fatalf("ValidateInputs: %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestValidateInputsEmptyAndIntegers(t *testing.T) {
	w := Workflow{Inputs: []Input{{Name: "n", Type: InputInteger}}}
	tests := []struct{ in, want string }{
		{"", `{}`},
		{" \n", `{}`},
		{`{}`, `{}`},
		{`{"n":-0}`, `{"n":0}`},
		{`{"n":-9223372036854775808}`, `{"n":-9223372036854775808}`},
	}
	for _, tt := range tests {
		got, err := w.ValidateInputs(json.RawMessage(tt.in))
		if err != nil {
			t.Errorf("ValidateInputs(%q): %v", tt.in, err)
			continue
		}
		if string(got) != tt.want {
			t.Errorf("ValidateInputs(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestValidateInputsRejects(t *testing.T) {
	w := inputWorkflow()
	tests := []struct {
		name string
		in   string
		path string
	}{
		{"duplicate key", `{"issue":"x","issue":"y"}`, "inputs.issue"},
		{"undeclared", `{"issue":"x","extra":1}`, "inputs.extra"},
		{"missing required", `{}`, "inputs.issue"},
		{"empty payload with required", ``, "inputs.issue"},
		{"string type", `{"issue":5}`, "inputs.issue"},
		{"null", `{"issue":null}`, "inputs.issue"},
		{"nested object", `{"issue":{"text":"x"}}`, "inputs.issue"},
		{"too long", `{"issue":"` + strings.Repeat("x", 33) + `"}`, "inputs.issue"},
		{"string enum", `{"issue":"x","mode":"slow"}`, "inputs.mode"},
		{"integer as float", `{"issue":"x","priority":1.0}`, "inputs.priority"},
		{"integer exponent", `{"issue":"x","priority":1e0}`, "inputs.priority"},
		{"integer as string", `{"issue":"x","priority":"1"}`, "inputs.priority"},
		{"integer enum", `{"issue":"x","priority":4}`, "inputs.priority"},
		{"integer overflow", `{"issue":"x","priority":9223372036854775808}`, "inputs.priority"},
		{"boolean type", `{"issue":"x","dry_run":"true"}`, "inputs.dry_run"},
		{"not an object", `["x"]`, "inputs"},
		{"trailing value", `{"issue":"x"} {}`, "inputs"},
		{"truncated", `{"issue":`, "inputs.issue"},
		{"trailing comma", `{"issue":"x",}`, "inputs"},
		{"invalid UTF-8", "{\"issue\":\"\xff\"}", "inputs"},
		{"too large", strings.Repeat(" ", MaxInputsPayloadBytes+1), "inputs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := w.ValidateInputs(json.RawMessage(tt.in))
			if err == nil {
				t.Fatalf("got %s, want an error at %s", got, tt.path)
			}
			var errs InputErrors
			if !errors.As(err, &errs) {
				t.Fatalf("got %T %v, want InputErrors", err, err)
			}
			found := false
			for _, e := range errs {
				found = found || e.Path == tt.path
			}
			if !found {
				t.Errorf("got %v, want an error at %s", err, tt.path)
			}
		})
	}
}

func TestValidateInputsReportsAllProblems(t *testing.T) {
	w := inputWorkflow()
	_, err := w.ValidateInputs(json.RawMessage(`{"priority":"high","dry_run":1}`))
	var errs InputErrors
	if !errors.As(err, &errs) || len(errs) != 3 {
		t.Fatalf("got %v, want three errors", err)
	}
}

func inputWorkflow() Workflow {
	return Workflow{Inputs: []Input{
		{Name: "dry_run", Type: InputBoolean},
		{Name: "issue", Type: InputString, Required: true, MaxBytes: 32},
		{Name: "mode", Type: InputString, MaxBytes: 16, Enum: []string{"fast", "safe"}},
		{Name: "priority", Type: InputInteger, Enum: []string{"1", "2", "3"}},
	}}
}

func TestCanonicalInputs(t *testing.T) {
	got, err := CanonicalInputs(json.RawMessage(`{"n":-0,"issue":"<x>","flag":true}`))
	if want := `{"flag":true,"issue":"\u003cx\u003e","n":0}`; err != nil || string(got) != want {
		t.Fatalf("CanonicalInputs = %s, %v, want %s", got, err, want)
	}
	if empty, err := CanonicalInputs(json.RawMessage(" \n\t ")); err != nil || string(empty) != "{}" {
		t.Fatalf("CanonicalInputs(whitespace) = %s, %v", empty, err)
	}
	for _, raw := range []string{
		`[]`, `{"x":1,"x":2}`, `{"x":1e0}`, `{"x":null}`, `{}{}`,
		"{\"x\":\"\xff\"}", strings.Repeat(" ", MaxInputsPayloadBytes+1),
	} {
		if _, err := CanonicalInputs(json.RawMessage(raw)); err == nil {
			t.Errorf("CanonicalInputs(%q) accepted invalid input", raw)
		}
	}
}
