package agents

import "testing"

func TestDecodeEvent(t *testing.T) {
	for _, tt := range []struct {
		line      string
		ok, exact bool
		result    string
	}{
		{`{"tokens":5,"result":"done"}`, true, true, "done"},
		{`{"tokens":"5","result":"done"}`, true, false, "done"},
		{`{"tokens":{"in":5},"result":"done"}`, true, false, "done"},
		{`{"tokens":5,"result":"do`, false, false, ""},
		{`warning: not an event`, false, false, ""},
	} {
		var event struct {
			Tokens int    `json:"tokens"`
			Result string `json:"result"`
		}
		if ok, exact := DecodeEvent([]byte(tt.line), &event); ok != tt.ok || exact != tt.exact || event.Result != tt.result {
			t.Errorf("DecodeEvent(%s) = %t, %t, result %q", tt.line, ok, exact, event.Result)
		}
	}
}
