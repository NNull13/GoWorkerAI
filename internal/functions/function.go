// Package functions reads the code of the tools that a person writes: one function
// with its input and its output. The code itself says what goes in, what comes out
// and which keys it needs, so nobody declares it twice. Nothing here runs it.
package functions

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Languages that a function can be written in.
const (
	Go     = "go"
	Python = "python"
)

const (
	// MaxSource bounds the code of a function in bytes.
	MaxSource = 64 << 10
	// MaxExamples bounds the examples of a function.
	MaxExamples = 20
	// MaxFields bounds what goes in, and what comes out.
	MaxFields = 32
)

// Types of a field, which are the ones of the inputs and answers of a workflow.
const (
	Text    = "string"
	Integer = "integer"
	Decimal = "decimal"
	Boolean = "boolean"
)

// Function is a tool made of code, as a person writes it.
type Function struct {
	Language string `json:"language"`
	Source   string `json:"source"`
	// Outside says that it sends, publishes, pays or deletes something.
	Outside  bool      `json:"outside,omitempty"`
	Examples []Example `json:"examples,omitempty"`
}

// Field is one value that goes in or comes out.
type Field struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	// Optional is an input that the caller may leave out.
	Optional bool `json:"optional,omitempty"`
}

// Description is what the code says about itself.
type Description struct {
	Inputs, Outputs []Field
	// Keys are the environment variables that it reads.
	Keys []string
	// Network says that the code can reach beyond this computer, or run programs.
	Network bool
	// Rehearsable says that its requests can be answered without sending them.
	Rehearsable bool
}

// Codes of a problem that the person can correct.
const (
	Syntax      = "syntax"
	NoInput     = "no_input"
	NoOutput    = "no_output"
	NoRun       = "no_run"
	FieldType   = "field_type"
	FieldName   = "field_name"
	ManyFields  = "many_fields"
	Library     = "library"
	PackageName = "package"
	TooLong     = "too_long"
	NoLanguage  = "language"
)

// Problem is something to correct in the code. Line is 0 when it has no place.
type Problem struct {
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Describe reads the code. With problems, the description holds what it could read.
func Describe(language, source string) (Description, []Problem) {
	if len(source) > MaxSource {
		return Description{}, []Problem{{Code: TooLong, Message: fmt.Sprintf("the code is longer than %d KiB", MaxSource>>10)}}
	}
	var d Description
	var problems []Problem
	switch language {
	case Go:
		d, problems = describeGo(source)
	case Python:
		d, problems = describePython(source)
	default:
		return Description{}, []Problem{{Code: NoLanguage, Message: fmt.Sprintf("the language must be %s or %s", Go, Python)}}
	}
	if len(d.Inputs) > MaxFields || len(d.Outputs) > MaxFields {
		problems = append(problems, Problem{Code: ManyFields, Message: fmt.Sprintf("a function takes and returns %d fields at most", MaxFields)})
	}
	slices.Sort(d.Keys)
	d.Keys = slices.Compact(d.Keys)
	return d, problems
}

// Schema is the JSON schema of the inputs, for the agents that call the function.
func (d Description) Schema() map[string]any {
	properties := make(map[string]any, len(d.Inputs))
	required := []any{}
	for _, f := range d.Inputs {
		kind := f.Type
		if kind == Decimal {
			kind = "number"
		}
		property := map[string]any{"type": kind}
		if f.Description != "" {
			property["description"] = f.Description
		}
		properties[f.Name] = property
		if !f.Optional {
			required = append(required, f.Name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// SecretOf names the secret that holds the value of a key.
func SecretOf(key string) string { return strings.ToLower(key) }

// ownKeys are the variables that every program has. They are not keys.
var ownKeys = map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "TMPDIR": true, "SHELL": true, "TZ": true, "GOPATH": true, "GOCACHE": true, "GOMODCACHE": true}

func addKey(keys []string, name string) []string {
	if name == "" || ownKeys[name] || strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "GOWORKER_") {
		return keys
	}
	return append(keys, name)
}

// fieldName reports whether a name can be a field of a workflow.
func fieldName(name string) bool {
	if name == "" || len(name) > 64 || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// How an example compares a field that came out.
const (
	Exactly  = "exactly"
	Contains = "contains"
	Any      = "any"
)

// Expect is what must come out in one field.
type Expect struct {
	Is    string          `json:"is"`
	Value json.RawMessage `json:"value,omitempty"`
}

// Example says that something goes in and what must come out.
type Example struct {
	Input map[string]json.RawMessage `json:"input"`
	// Output has the fields to compare. The others can have any value.
	Output map[string]Expect `json:"output,omitempty"`
	// Fails says that the function must return an error, which contains Error.
	Fails bool   `json:"fails,omitempty"`
	Error string `json:"error,omitempty"`
	// Answer is what the service would answer in the rehearsal of a function that
	// acts outside.
	Answer *Answer `json:"answer,omitempty"`
}

// Answer is the pretended response of a service.
type Answer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}
