package manifest

import (
	"strings"
	"testing"
)

const outputFields = `"output": {"fields": [
	{"name": "verdict", "type": "string", "required": true, "max_bytes": 16, "enum": ["ok", "fail"]},
	{"name": "issues", "type": "integer"}
], "max_bytes": 2048}`

func withOutput(after, output string) string {
	return strings.Replace(specJSON, after, after+`, `+output, 1)
}

func TestOutputValid(t *testing.T) {
	cat, _, err := ParseSnapshot([]byte(withOutput(`"id": "implement"`, outputFields)), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	out := cat.Workflows["fix"].Steps[0].Output
	if out == nil || out.MaxBytes != 2048 || len(out.Fields) != 2 || out.Fields[0].Name != "verdict" ||
		!out.Fields[0].Required || out.Fields[0].MaxBytes != 16 || out.Fields[1].Type != "integer" {
		t.Fatalf("output = %+v", out)
	}
	if other := cat.Workflows["fix"].Steps[1].Output; other != nil {
		t.Fatalf("check step output = %+v", other)
	}
}

func TestOutputYAML(t *testing.T) {
	manifest := strings.Replace(specYAML, "profile: senior-dev}",
		"profile: senior-dev, output: {fields: [{name: verdict, type: string, max_bytes: 8}]}}", 1)
	path := writeFile(t, t.TempDir(), "valid.yaml", manifest)
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Parse(snapshot, testAdapters)
	if out := cat.Workflows["fix"].Steps[0].Output; err != nil || out == nil || out.Limit() != 16384 {
		t.Fatalf("output = %+v, %v", out, err)
	}
}

func TestOutputErrors(t *testing.T) {
	for _, tt := range []struct {
		name, after, output, path, code, message string
	}{
		{"bad type", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "float"}]}`,
			"steps[0].output.fields[0].type", CodeInvalidValue, "unknown input type"},
		{"missing type", `"id": "implement"`, `"output": {"fields": [{"name": "a"}]}`,
			"steps[0].output.fields[0].type", CodeRequired, "type is required"},
		{"string without max_bytes", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "string"}]}`,
			"steps[0].output.fields[0].max_bytes", CodeRequired, "max_bytes"},
		{"duplicate field", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}, {"name": "a", "type": "boolean"}]}`,
			"steps[0].output.fields[1].name", CodeInvalidValue, "more than once"},
		{"no fields", `"id": "implement"`, `"output": {}`,
			"steps[0].output.fields", CodeRequired, "at least one field"},
		{"check step", `"id": "test"`, outputFields,
			"steps[1].output", CodeInvalidValue, "only valid on an agent step"},
		{"approval step", `"id": "review"`, outputFields,
			"steps[2].output", CodeInvalidValue, "only valid on an agent step"},
		{"max_bytes over limit", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": 65537}`,
			"steps[0].output.max_bytes", CodeTooLarge, "65536"},
		{"negative max_bytes", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": -1}`,
			"steps[0].output.max_bytes", CodeTooLarge, "65536"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := ParseSnapshot([]byte(withOutput(tt.after, tt.output)), testAdapters)
			if problems, ok := err.(Errors); ok {
				for _, problem := range problems {
					if problem.Path == "workflows.fix."+tt.path && problem.Code == tt.code &&
						strings.Contains(problem.Message, tt.message) {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at %s containing %q", err, tt.code, tt.path, tt.message)
		})
	}
}

func TestOutputMaxBytesAtLimit(t *testing.T) {
	data := withOutput(`"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": 65536}`)
	if _, _, err := ParseSnapshot([]byte(data), testAdapters); err != nil {
		t.Fatal(err)
	}
}
