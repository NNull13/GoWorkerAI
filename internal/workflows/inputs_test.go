package workflows

import (
	"encoding/json"
	"errors"
	"strconv"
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

func TestDecimalInputIsExact(t *testing.T) {
	t.Parallel()
	w := Workflow{Inputs: []Input{{Name: "amount", Type: InputDecimal}, {Name: "count", Type: InputInteger}}}
	for _, tt := range []struct{ raw, want string }{
		{`{"amount":1000.50}`, `{"amount":1000.5}`},
		{`{"amount":1000}`, `{"amount":1000}`},
		{`{"amount":-0.0}`, `{"amount":0}`},
		// Neither survives a trip through a float.
		{`{"amount":0.1000000000000000000001}`, `{"amount":0.1000000000000000000001}`},
		{`{"amount":12345678901234567890.01}`, `{"amount":12345678901234567890.01}`},
		{`{"amount":1e3}`, ""},
		{`{"amount":"1000.50"}`, ""},
		{`{"amount":null}`, ""},
		{`{"amount":[1]}`, ""},
		{`{"amount":1.` + strings.Repeat("1", 40) + `}`, ""},
		{`{"count":1.5}`, ""},
		{`{"count":12345678901234567890}`, ""},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			t.Parallel()
			got, err := w.ValidateInputs(json.RawMessage(tt.raw))
			if string(got) != tt.want || (err == nil) != (tt.want != "") {
				t.Errorf("ValidateInputs(%s) = %s, %v, want %s", tt.raw, got, err, tt.want)
			}
			// A submission takes the canonical form first; both have to agree.
			if canonical, err := CanonicalInputs(json.RawMessage(tt.raw)); tt.want != "" && (err != nil || string(canonical) != tt.want) {
				t.Errorf("CanonicalInputs(%s) = %s, %v, want %s", tt.raw, canonical, err, tt.want)
			}
		})
	}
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

func TestValidateTouchesPaths(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{"file", "README.md", false},
		{"bare directory", "internal", false},
		{"directory with trailing slash", "internal/", false},
		{"nested directory", "internal/platform/process/", false},
		{"spaces and unicode", "path with spaces/é.go", false},
		{"longest path", strings.Repeat("é", 128), false},
		{"empty", "", true},
		{"dot", ".", true},
		{"parent", "..", true},
		{"dot prefix", "./src", true},
		{"parent segment", "src/../a", true},
		{"dot segment", "src/./a", true},
		{"empty segment", "src//a", true},
		{"empty trailing segment", "src//", true},
		{"root", "/", true},
		{"leading slash", "/src", true},
		{"drive path", "C:/src", true},
		{"drive relative", "C:src", true},
		{"backslash", "src\\file", true},
		{"test file glob", "internal/platform/process/*_test.go", true},
		{"question glob", "src/?", true},
		{"class glob", "src/[ab]", true},
		{"brace glob", "src/{a,b}", true},
		{"tab", "src/\t", true},
		{"next line", "src/\u0085", true},
		{"nul", "src/\x00", true},
		{"invalid UTF-8", "src/\xff", true},
		{"too long", strings.Repeat("é", 129), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateTouches([]string{tt.path})
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateTouches(%q) error = %v, wantErr %v", tt.path, err, tt.wantErr)
			}
		})
	}
}

func TestValidateTouchesMessages(t *testing.T) {
	const accepted = "must be a file or directory path relative to the workspace (end a directory with / to include its subdirectories), without globs, '..' or a leading slash"
	tests := []struct {
		name  string
		paths []string
		want  string
	}{
		{"glob", []string{"internal/x/*_test.go"}, `touches path 1 ("internal/x/*_test.go") ` + accepted},
		{"second path", []string{"README.md", "../x"}, `touches path 2 ("../x") ` + accepted},
		{"absolute", []string{"/etc"}, `touches path 1 ("/etc") ` + accepted},
		{"duplicate", []string{"src/", "src/"}, "touches path 2 is a duplicate"},
		{"too long", []string{strings.Repeat("a", 257)}, "touches path 1 exceeds 256 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateTouches(tt.paths)
			if err == nil || err.Error() != tt.want {
				t.Errorf("ValidateTouches(%q) error = %v, want %q", tt.paths, err, tt.want)
			}
		})
	}
}

func TestValidateTouchesCount(t *testing.T) {
	paths := make([]string, 33)
	for i := range paths {
		paths[i] = strconv.Itoa(i)
	}
	if err := ValidateTouches(paths[:32]); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTouches(paths); err == nil {
		t.Error("accepted more than 32 paths")
	}
}

func TestValidateInputsChecksDynamicTouches(t *testing.T) {
	w := Workflow{
		Inputs: []Input{{Name: "paths", Type: InputString, MaxBytes: 1024}},
		Steps:  []Step{{Context: &StepContext{TouchesInput: "paths"}}},
	}
	for _, raw := range []string{`{}`, `{"paths":"cmd/\nREADME.md\n"}`} {
		got, err := w.ValidateInputs(json.RawMessage(raw))
		if err != nil || string(got) != raw {
			t.Fatalf("ValidateInputs(%s) = %s, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		`{"paths":""}`, `{"paths":"cmd/\n\nREADME.md"}`, `{"paths":"cmd/\ncmd/"}`,
		`{"paths":"cmd/\n../README.md"}`, `{"paths":"cmd/\r\nREADME.md"}`, `{"paths":[]}`,
	} {
		_, err := w.ValidateInputs(json.RawMessage(raw))
		var problems InputErrors
		if !errors.As(err, &problems) || len(problems) != 1 || problems[0].Path != "inputs.paths" {
			t.Errorf("ValidateInputs(%s) error = %v", raw, err)
		}
	}
}

func TestListHandoffValidation(t *testing.T) {
	t.Parallel()
	fields := []Input{{Name: "tasks", Type: InputList, Required: true, MaxItems: 1, Fields: []Input{{Name: "task", Type: InputString, Required: true, MaxBytes: 4}}}}
	for _, tt := range []struct {
		name, raw string
		valid     bool
	}{
		{"one", `{"tasks":[{"task":"ok"}]}`, true},
		{"empty", `{"tasks":[]}`, true},
		{"over limit", `{"tasks":[{"task":"one"},{"task":"two"}]}`, false},
		{"duplicate key", `{"tasks":[{"task":"one","task":"two"}]}`, false},
		{"missing field", `{"tasks":[{}]}`, false},
		{"wrong type", `{"tasks":[{"task":7}]}`, false},
		{"null", `{"tasks":null}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateObject("handoff", fields, []byte(tt.raw), 1024)
			if (err == nil) != tt.valid || tt.valid && string(got) != tt.raw {
				t.Fatalf("handoff = %s, %v", got, err)
			}
		})
	}
}
