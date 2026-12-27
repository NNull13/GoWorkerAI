package triggers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

// Field describes how to decode the rendered text for a workflow input.
type Field struct {
	Type     string
	MaxBytes int
}

type binding struct {
	name string
	spec Field
	tmpl *template.Template
}

// Mapping is an immutable set of input templates.
type Mapping struct {
	bindings []binding
}

// Compile parses every template and checks that the target fields exist.
func Compile(values map[string]string, fields map[string]Field) (Mapping, error) {
	var m Mapping
	for _, name := range slices.Sorted(maps.Keys(values)) {
		spec, ok := fields[name]
		if !ok {
			return Mapping{}, fmt.Errorf("input %q is not declared by the workflow", name)
		}
		if spec.Type == "string" && spec.MaxBytes <= 0 {
			return Mapping{}, fmt.Errorf("input %q must have a positive max_bytes", name)
		}
		tmpl, err := template.New(name).Option("missingkey=error").
			Funcs(template.FuncMap{"trunc": Trunc}).Parse(values[name])
		if err != nil {
			return Mapping{}, fmt.Errorf("input %q: %w", name, err)
		}
		m.bindings = append(m.bindings, binding{name, spec, tmpl})
	}
	return m, nil
}

// Render evaluates the templates and converts them to JSON primitives.
func (m Mapping) Render(fields map[string]any) (json.RawMessage, error) {
	values := make(map[string]any, len(m.bindings))
	for _, b := range m.bindings {
		limit := b.spec.MaxBytes
		if b.spec.Type != "string" {
			limit = 64
		}
		output := boundedOutput{limit: limit}
		if err := b.tmpl.Execute(&output, fields); err != nil {
			return nil, fmt.Errorf("input %q: %w", b.name, err)
		}
		text := output.buffer.String()
		switch b.spec.Type {
		case "string":
			if output.overflow {
				text = truncate(text, limit)
			}
			values[b.name] = text
		case "integer":
			v, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
			if err != nil || output.overflow {
				return nil, fmt.Errorf("input %q must render an integer", b.name)
			}
			values[b.name] = v
		case "decimal":
			v, ok := rules.Decimal(strings.TrimSpace(text))
			if !ok || output.overflow {
				return nil, fmt.Errorf("input %q must render a number such as 1000.5", b.name)
			}
			values[b.name] = json.Number(v)
		case "boolean":
			switch strings.TrimSpace(text) {
			case "true":
				values[b.name] = true
			case "false":
				values[b.name] = false
			default:
				return nil, fmt.Errorf("input %q must render true or false", b.name)
			}
			if output.overflow {
				return nil, fmt.Errorf("input %q exceeds the boolean length limit", b.name)
			}
		default:
			return nil, fmt.Errorf("input %q has unsupported type %q", b.name, b.spec.Type)
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(values); err != nil {
		return nil, err
	}
	result := bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	if len(result) > 128<<10 {
		return nil, errors.New("rendered trigger inputs exceed 128 KiB")
	}
	return result, nil
}

type boundedOutput struct {
	buffer   strings.Builder
	limit    int
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	remaining := b.limit - b.buffer.Len()
	b.overflow = b.overflow || len(p) > remaining
	_, _ = b.buffer.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

// Trunc cuts a string to a byte limit at a rune boundary, including a marker.
func Trunc(limit int, s string) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	return truncate(s, limit)
}

func truncate(s string, limit int) string {
	if limit < len("…") {
		return strings.Repeat(".", limit)
	}
	cut := limit - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
