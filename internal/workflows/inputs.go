package workflows

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

// ValidateInputs checks a task's input payload against the inputs declared
// by w and returns it in canonical form: compact JSON with sorted keys,
// numbers in plain decimal form and no HTML escaping. Equal requests thus
// normalize to equal bytes, which idempotency checks can compare.
//
// The payload must be a single JSON object of at most
// MaxInputsPayloadBytes, without duplicate keys and with declared fields
// only. An empty payload counts as an empty object. Null is never a valid
// value. Every problem is reported in InputErrors.
func (w Workflow) ValidateInputs(inputs json.RawMessage) (json.RawMessage, error) {
	canonical, err := ValidateObject("inputs", w.Inputs, inputs, MaxInputsPayloadBytes)
	if err != nil {
		return nil, err
	}
	var errs InputErrors
	checked := make(map[string]bool)
	for _, step := range w.Steps {
		if step.Context == nil {
			continue
		}
		name := step.Context.TouchesInput
		if name == "" || checked[name] {
			continue
		}
		checked[name] = true
		if err := ValidateTouches(step.Context.ResolveTouches(canonical)); err != nil {
			errs = append(errs, InputError{"inputs." + name, err.Error()})
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return canonical, nil
}

const maxTouches = 32

// ValidateTouches checks each path's spelling without accessing the workspace.
func ValidateTouches(paths []string) error {
	if len(paths) > maxTouches {
		return fmt.Errorf("at most %d touches paths are allowed", maxTouches)
	}
	seen := make(map[string]bool, len(paths))
	for i, value := range paths {
		path := strings.TrimSuffix(value, "/")
		switch {
		case len(value) > 256:
			return fmt.Errorf("touches path %d exceeds 256 bytes", i+1)
		case path == ".", !fs.ValidPath(path), hasDrivePrefix(path),
			strings.ContainsAny(path, `\*?[]{}`), strings.ContainsFunc(path, unicode.IsControl):
			return fmt.Errorf("touches path %d (%q) must be a file or directory path relative to the workspace (end a directory with / to include its subdirectories), without globs, '..' or a leading slash", i+1, value)
		case seen[value]:
			return fmt.Errorf("touches path %d is a duplicate", i+1)
		}
		seen[value] = true
	}
	return nil
}

func hasDrivePrefix(path string) bool {
	return len(path) >= 2 && path[1] == ':' &&
		('a' <= path[0] && path[0] <= 'z' || 'A' <= path[0] && path[0] <= 'Z')
}

// ResolveTouches returns the literal or admission-validated paths for this step.
func (c *StepContext) ResolveTouches(inputs json.RawMessage) []string {
	if c == nil {
		return nil
	}
	if c.TouchesInput == "" {
		return c.Touches
	}
	// The input object and its string field have already been type-checked.
	var values map[string]json.RawMessage
	if json.Unmarshal(inputs, &values) != nil {
		return nil
	}
	var value string
	if json.Unmarshal(values[c.TouchesInput], &value) != nil {
		return nil
	}
	return strings.SplitN(strings.TrimSuffix(value, "\n"), "\n", maxTouches+1)
}

// ValidateObject checks a JSON object against declared fields and returns it
// in the canonical form described at ValidateInputs. Problem paths start at
// root. Undeclared fields are errors. A payload over limit bytes is rejected.
func ValidateObject(root string, fields []Input, payload json.RawMessage, limit int) (json.RawMessage, error) {
	values, err := decodeObject(root, payload, limit)
	if err != nil {
		return nil, err
	}
	schema := make(map[string]Input, len(fields))
	for _, in := range fields {
		schema[in.Name] = in
	}
	var errs InputErrors
	out := make(map[string]any, len(values))
	for _, name := range slices.Sorted(maps.Keys(values)) {
		in, ok := schema[name]
		if !ok {
			errs = append(errs, InputError{root + "." + name, "input is not declared by the workflow"})
			continue
		}
		if in.Type == InputList {
			items, problem := in.checkList(root+"."+name, values[name], limit)
			if problem != nil {
				errs = append(errs, problem...)
			} else {
				out[name] = items
			}
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(values[name]))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			errs = append(errs, InputError{root + "." + name, err.Error()})
			continue
		}
		v, problem := in.check(value)
		if problem != "" {
			errs = append(errs, InputError{root + "." + name, problem})
			continue
		}
		out[name] = v
	}
	for _, name := range slices.Sorted(maps.Keys(schema)) {
		if _, ok := values[name]; !ok && schema[name].Required {
			errs = append(errs, InputError{root + "." + name, "required input is missing"})
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// MaxInputsPayloadBytes bounds the encoded task input payload.
const MaxInputsPayloadBytes = 1 << 20

// InputError describes an invalid input or payload.
type InputError struct {
	Path    string
	Message string
}

func (e InputError) Error() string {
	return "INPUT_INVALID at " + e.Path + ": " + e.Message
}

// InputErrors collects input validation failures in field order.
type InputErrors []InputError

func (e InputErrors) Error() string {
	if len(e) == 1 {
		return e[0].Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d configuration errors:", len(e))
	for _, err := range e {
		b.WriteString("\n\t")
		b.WriteString(err.Error())
	}
	return b.String()
}

func decodeObject(root string, inputs json.RawMessage, limit int) (map[string]json.RawMessage, error) {
	if len(inputs) > limit {
		return nil, InputErrors{{root, fmt.Sprintf("payload exceeds %d bytes", limit)}}
	}
	if !utf8.Valid(inputs) {
		return nil, InputErrors{{root, "payload is not valid UTF-8"}}
	}
	if len(bytes.Trim(inputs, " \t\r\n")) == 0 {
		return nil, nil
	}

	d := json.NewDecoder(bytes.NewReader(inputs))
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, InputErrors{{root, "payload must be a JSON object"}}
	}
	values := make(map[string]json.RawMessage)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, InputErrors{{root, err.Error()}}
		}
		name, ok := key.(string)
		if !ok {
			return nil, InputErrors{{root, "object key must be a string"}}
		}
		if _, exists := values[name]; exists {
			return nil, InputErrors{{root + "." + name, "key is defined more than once"}}
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, InputErrors{{root + "." + name, err.Error()}}
		}
		values[name] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, InputErrors{{root, err.Error()}}
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, InputErrors{{root, "unexpected data after the top-level value"}}
	}
	return values, nil
}

func (in Input) checkList(path string, raw json.RawMessage, limit int) ([]json.RawMessage, InputErrors) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, InputErrors{{path, "must be an array of objects"}}
	}
	if len(items) > in.MaxItems {
		return nil, InputErrors{{path, fmt.Sprintf("has %d items, more than max_items %d", len(items), in.MaxItems)}}
	}
	var problems InputErrors
	for i, item := range items {
		itemPath := fmt.Sprintf("%s[%d]", path, i)
		normalized, err := ValidateObject(itemPath, in.Fields, item, limit)
		if err != nil {
			var invalid InputErrors
			if errors.As(err, &invalid) {
				problems = append(problems, invalid...)
			} else {
				problems = append(problems, InputError{itemPath, err.Error()})
			}
		} else {
			items[i] = normalized
		}
	}
	return items, problems
}

// check validates one decoded value and returns its normalized form, or a
// description of the problem.
func (in Input) check(v any) (any, string) {
	switch in.Type {
	case InputString:
		s, ok := v.(string)
		if !ok {
			return nil, "must be a string"
		}
		if len(s) > in.MaxBytes {
			return nil, fmt.Sprintf("is %d bytes, more than max_bytes %d", len(s), in.MaxBytes)
		}
		if len(in.Enum) > 0 && !slices.Contains(in.Enum, s) {
			return nil, fmt.Sprintf("must be one of %q", in.Enum)
		}
		return s, ""
	case InputInteger:
		n, ok := v.(json.Number)
		if !ok {
			return nil, "must be an integer"
		}
		i, err := strconv.ParseInt(n.String(), 10, 64)
		if err != nil {
			return nil, "must be an integer that fits in 64 bits"
		}
		canonical := strconv.FormatInt(i, 10)
		if len(in.Enum) > 0 && !slices.Contains(in.Enum, canonical) {
			return nil, fmt.Sprintf("must be one of %q", in.Enum)
		}
		return json.Number(canonical), ""
	case InputBoolean:
		b, ok := v.(bool)
		if !ok {
			return nil, "must be a boolean"
		}
		return b, ""
	case InputDecimal:
		n, _ := v.(json.Number)
		canonical, ok := rules.Decimal(n.String())
		if !ok {
			return nil, "must be a number of at most 32 characters without an exponent, such as 1000.5"
		}
		return json.Number(canonical), ""
	}
	return nil, fmt.Sprintf("has unsupported declared type %q", in.Type)
}

// CanonicalInputs produces the schema-independent bytes used for idempotency.
func CanonicalInputs(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > MaxInputsPayloadBytes {
		return nil, fmt.Errorf("inputs payload exceeds %d bytes", MaxInputsPayloadBytes)
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("inputs payload is not valid UTF-8")
	}
	if len(bytes.Trim(raw, " \t\r\n")) == 0 {
		return json.RawMessage("{}"), nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("inputs must be a JSON object")
	}
	obj := make(map[string]any)
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := k.(string)
		if _, duplicate := obj[key]; duplicate || !ok {
			return nil, fmt.Errorf("invalid or duplicate input key %q", k)
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		switch typed := value.(type) {
		case string, bool:
		case json.Number:
			n, ok := rules.Decimal(typed.String())
			if !ok {
				return nil, fmt.Errorf("input %q must use a number of at most 32 characters without an exponent", key)
			}
			value = json.Number(n)
		default:
			return nil, fmt.Errorf("input %q must be a string, number, or boolean", key)
		}
		obj[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected a single JSON input object")
	}
	return json.Marshal(obj)
}
