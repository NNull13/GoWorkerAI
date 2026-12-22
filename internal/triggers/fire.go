package triggers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

var (
	// errDuplicateField reports a repeated key in manual event data.
	errDuplicateField = errors.New("data has a duplicate field")
	// errInvalidJSON reports manual event data that is not valid JSON.
	errInvalidJSON = errors.New("data is not valid JSON")
)

// FireFields decodes a manual event's data. It preserves numbers and rejects
// ambiguous keys before exposing the data to a template. Absent data and a
// JSON null both give an empty object. Errors are fixed messages that never
// echo keys or decoder text.
func FireFields(requestID string, raw json.RawMessage) (map[string]any, error) {
	data := make(map[string]any)
	if trimmed := bytes.TrimSpace(raw); len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) {
		if !utf8.Valid(raw) {
			return nil, errors.New("data must be valid UTF-8")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		token, err := dec.Token()
		if err != nil || token != json.Delim('{') {
			return nil, errors.New("data must be a JSON object")
		}
		for dec.More() {
			token, err := dec.Token()
			if err != nil {
				return nil, errInvalidJSON
			}
			key := token.(string)
			if _, exists := data[key]; exists {
				return nil, errDuplicateField
			}
			var value any
			if err := dec.Decode(&value); err != nil {
				return nil, errInvalidJSON
			}
			data[key] = value
		}
		if _, err := dec.Token(); err != nil {
			return nil, errInvalidJSON
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, errors.New("data must be a single JSON object")
		}
	}
	return map[string]any{"request_id": requestID, "data": data}, nil
}
