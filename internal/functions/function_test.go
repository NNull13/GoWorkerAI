package functions

import (
	"reflect"
	"testing"
)

const goWords = `package tool

import "strings"

// Input is what goes in.
type Input struct {
	Text  string ` + "`json:\"text\"`" + ` // The text to count
	Least int    ` + "`json:\"least,omitempty\"`" + `
}

type Output struct {
	Words int
	Ratio float64 ` + "`json:\"ratio\"`" + `
	Long  bool    ` + "`json:\"long\"`" + `
}

func Run(in Input) (Output, error) {
	return Output{Words: len(strings.Fields(in.Text))}, nil
}
`

const pythonWords = `import os
from dataclasses import dataclass

@dataclass
class Input:
    text: str  # The text to count
    least: int = 0

@dataclass
class Output:
    Words: int
    ratio: float
    long: bool

def run(data: Input) -> Output:
    count: str = 1
    return Output(Words=len(data.text.split()), ratio=1.0, long=False)
`

func TestDescribe(t *testing.T) {
	t.Parallel()
	for language, source := range map[string]string{Go: goWords, Python: pythonWords} {
		d, problems := Describe(language, source)
		if len(problems) != 0 {
			t.Fatalf("%s: problems = %+v", language, problems)
		}
		in := []Field{{Name: "text", Type: Text, Description: "The text to count"}, {Name: "least", Type: Integer, Optional: true}}
		out := []Field{{Name: "Words", Type: Integer}, {Name: "ratio", Type: Decimal}, {Name: "long", Type: Boolean}}
		if !reflect.DeepEqual(d.Inputs, in) || !reflect.DeepEqual(d.Outputs, out) || d.Network {
			t.Errorf("%s: description = %+v", language, d)
		}
		schema := d.Schema()
		if !reflect.DeepEqual(schema["required"], []any{"text"}) {
			t.Errorf("%s: schema = %v", language, schema)
		}
	}
}

func TestDescribeProblems(t *testing.T) {
	t.Parallel()
	const run = "func Run(in Input) (Output, error) { return Output{}, nil }\n"
	for _, tt := range []struct {
		name, language, source string
		want                   []Problem
	}{
		{"broken Go", Go, "package tool\nfunc {", []Problem{{Line: 2, Code: Syntax}}},
		{"nothing in Go", Go, "package tool\n", []Problem{{Code: NoInput}, {Code: NoOutput}, {Code: NoRun}}},
		{"another package and a library", Go, "package main\nimport \"github.com/x/y\"\ntype Input struct{}\ntype Output struct{}\n" + run, []Problem{{Line: 1, Code: PackageName}, {Line: 2, Code: Library}}},
		{"fields", Go, "package tool\ntype Input struct {\n\tA []string\n\tb string\n}\ntype Output struct{}\n" + run, []Problem{{Line: 3, Code: FieldType}, {Line: 4, Code: FieldName}}},
		{"another Run", Go, "package tool\ntype Input struct{}\ntype Output struct{}\nfunc Run(in Input) Output { return Output{} }", []Problem{{Code: NoRun}}},
		{"nothing in Python", Python, "x = 1\n", []Problem{{Code: NoInput}, {Code: NoOutput}, {Code: NoRun}}},
		{"a list in Python", Python, "class Input:\n    a: list[str]\nclass Output:\n    b: str\ndef run(data):\n    pass\n", []Problem{{Line: 2, Code: FieldType}}},
		{"another language", "perl", "", []Problem{{Code: NoLanguage}}},
	} {
		_, problems := Describe(tt.language, tt.source)
		for i := range problems {
			if problems[i].Message == "" {
				t.Errorf("%s: problem %d has no message", tt.name, i)
			}
			problems[i].Message, problems[i].Column = "", 0
		}
		if !reflect.DeepEqual(problems, tt.want) {
			t.Errorf("%s: problems = %+v, want %+v", tt.name, problems, tt.want)
		}
	}
}
