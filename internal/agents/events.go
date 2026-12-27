package agents

import (
	"encoding/json"
	"errors"
)

// DecodeEvent reads a line of an agent's event stream into event; ok says that
// the line is a JSON object. A field of another type, as a newer version of the
// agent may send, leaves the rest of the event decoded and exact false: the
// zero of a number may then be one that could not be read.
func DecodeEvent(line []byte, event any) (ok, exact bool) {
	err := json.Unmarshal(line, event)
	return err == nil || errors.As(err, new(*json.UnmarshalTypeError)), err == nil
}
