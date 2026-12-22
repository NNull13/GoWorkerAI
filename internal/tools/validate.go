package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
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

func validateValue(s map[string]any, v any) error {
	fail := func() error { return errors.New("value does not match schema") }
	switch s["type"] {
	case "object":
		if _, ok := v.(map[string]any); !ok {
			return fail()
		}
	case "array":
		if _, ok := v.([]any); !ok {
			return fail()
		}
	case "string":
		if _, ok := v.(string); !ok {
			return fail()
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fail()
		}
	case "number", "integer":
		n, ok := v.(json.Number)
		if !ok {
			return fail()
		}
		f, e := n.Float64()
		if e != nil || s["type"] == "integer" && math.Trunc(f) != f {
			return fail()
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		match := false
		for _, x := range enum {
			a, _ := json.Marshal(x)
			b, _ := json.Marshal(v)
			var av, bv any
			_ = json.Unmarshal(a, &av)
			_ = json.Unmarshal(b, &bv)
			if reflect.DeepEqual(av, bv) {
				match = true
				break
			}
		}
		if !match {
			return fail()
		}
	}
	if str, ok := v.(string); ok {
		if n, exists := s["maxLength"]; exists {
			var limit int
			if _, err := fmt.Sscan(fmt.Sprint(n), &limit); err != nil || utf8.RuneCountInString(str) > limit {
				return fail()
			}
		}
	}
	if obj, ok := v.(map[string]any); ok {
		if required, ok := s["required"].([]any); ok {
			for _, r := range required {
				if name, ok := r.(string); ok {
					if _, present := obj[name]; !present {
						return fail()
					}
				}
			}
		}
		props, _ := s["properties"].(map[string]any)
		for key, val := range obj {
			child, found := props[key]
			if !found {
				if s["additionalProperties"] == false {
					return fail()
				}
				continue
			}
			if sub, ok := child.(map[string]any); ok {
				if err := validateValue(sub, val); err != nil {
					return err
				}
			}
		}
	}
	if a, ok := v.([]any); ok {
		if sub, ok := s["items"].(map[string]any); ok {
			for _, x := range a {
				if err := validateValue(sub, x); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
