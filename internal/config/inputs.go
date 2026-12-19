package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// ValidateInputs checks a task's input payload against the inputs declared
// by w and returns it in canonical form: compact JSON with sorted keys,
// integers in plain decimal form and no HTML escaping. Equal requests thus
// normalize to equal bytes, which idempotency checks can compare.
//
// The payload must be a single JSON object of at most
// MaxInputsPayloadBytes, without duplicate keys and with declared fields
// only. An empty payload counts as an empty object. Null is never a valid
// value. Every problem is reported in Errors with CodeInputInvalid.
func (w Workflow) ValidateInputs(inputs json.RawMessage) (json.RawMessage, error) {
	if len(inputs) > MaxInputsPayloadBytes {
		return nil, newErrors(CodeInputInvalid, "inputs", "payload exceeds %d bytes", MaxInputsPayloadBytes)
	}
	if !utf8.Valid(inputs) {
		return nil, newErrors(CodeInputInvalid, "inputs", "payload is not valid UTF-8")
	}

	values := map[string]any{}
	if data := bytes.Trim(inputs, " \t\r\n"); len(data) > 0 {
		tree, perr := decodeJSON(data, "inputs")
		if perr != nil {
			return nil, newErrors(CodeInputInvalid, perr.Path, "%s", perr.Message)
		}
		obj, ok := tree.(map[string]any)
		if !ok {
			return nil, newErrors(CodeInputInvalid, "inputs", "payload must be a JSON object")
		}
		values = obj
	}

	var errs Errors
	out := make(map[string]any, len(values))
	for _, name := range sortedKeys(values) {
		path := joinPath("inputs", name)
		in, ok := w.Inputs[name]
		if !ok {
			errs.add(CodeInputInvalid, path, "input is not declared by the workflow")
			continue
		}
		v, problem := in.check(values[name])
		if problem != "" {
			errs.add(CodeInputInvalid, path, "%s", problem)
			continue
		}
		out[name] = v
	}
	for _, name := range sortedKeys(w.Inputs) {
		if _, ok := values[name]; !ok && w.Inputs[name].Required {
			errs.add(CodeInputInvalid, joinPath("inputs", name), "required input is missing")
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}

	data, err := marshalCanonical(out)
	if err != nil {
		return nil, err
	}
	return data, nil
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
	}
	return nil, fmt.Sprintf("has unsupported declared type %q", in.Type)
}
