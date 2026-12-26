package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"unicode/utf8"
)

// Validate checks JSON against the supported type, properties, required,
// additionalProperties, enum, items and maxLength schema keywords.
func Validate(schema map[string]any, input json.RawMessage) error {
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return errors.New("malformed JSON")
	}
	var extra any
	if !errors.Is(d.Decode(&extra), io.EOF) {
		return errors.New("malformed JSON")
	}
	return validateValue(schema, v)
}

// errMismatch is the only answer to a value that the schema rejects, so that a
// message never repeats a value.
var errMismatch = errors.New("value does not match schema")

func validateValue(s map[string]any, v any) error {
	if enum, ok := s["enum"].([]any); !hasType(s["type"], v) || (ok && !slices.ContainsFunc(enum, func(x any) bool { return sameJSON(x, v) })) {
		return errMismatch
	}
	switch v := v.(type) {
	case string:
		return validateLength(s, v)
	case map[string]any:
		return validateObject(s, v)
	case []any:
		items, ok := s["items"].(map[string]any)
		if !ok {
			return nil
		}
		for _, x := range v {
			if err := validateValue(items, x); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasType reports whether v is of a schema type. A type that the schema does
// not support accepts every value.
func hasType(want, v any) bool {
	ok := true
	switch want {
	case "object":
		_, ok = v.(map[string]any)
	case "array":
		_, ok = v.([]any)
	case "string":
		_, ok = v.(string)
	case "boolean":
		_, ok = v.(bool)
	case "number", "integer":
		n, isNumber := v.(json.Number)
		f, err := n.Float64()
		ok = isNumber && err == nil && (want == "number" || math.Trunc(f) == f)
	}
	return ok
}

// sameJSON compares two values as JSON, so that 1 equals 1.0.
func sameJSON(a, b any) bool {
	var values [2]any
	for i, v := range []any{a, b} {
		data, _ := json.Marshal(v)
		_ = json.Unmarshal(data, &values[i])
	}
	return reflect.DeepEqual(values[0], values[1])
}

func validateLength(s map[string]any, text string) error {
	n, ok := s["maxLength"]
	if !ok {
		return nil
	}
	var limit int
	if _, err := fmt.Sscan(fmt.Sprint(n), &limit); err != nil || utf8.RuneCountInString(text) > limit {
		return errMismatch
	}
	return nil
}

func validateObject(s, obj map[string]any) error {
	required, _ := s["required"].([]any)
	for _, r := range required {
		if name, ok := r.(string); ok {
			if _, present := obj[name]; !present {
				return errMismatch
			}
		}
	}
	props, _ := s["properties"].(map[string]any)
	for key, val := range obj {
		child, found := props[key]
		if !found && s["additionalProperties"] == false {
			return errMismatch
		}
		if sub, ok := child.(map[string]any); ok {
			if err := validateValue(sub, val); err != nil {
				return err
			}
		}
	}
	return nil
}
