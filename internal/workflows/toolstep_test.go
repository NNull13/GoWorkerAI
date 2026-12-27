package workflows

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
)

func TestToolInput(t *testing.T) {
	tool := Tool{Kind: "code", Inputs: []functions.Field{
		{Name: "phone", Type: functions.Text}, {Name: "total", Type: functions.Decimal}, {Name: "text", Type: functions.Text},
		{Name: "note", Type: functions.Text}, {Name: "task", Type: functions.Text}, {Name: "count", Type: functions.Text}, {Name: "extra", Type: functions.Text, Optional: true},
	}}
	step := Step{With: map[string]Value{
		"total": {From: "read.total"}, "text": {From: "write"}, "note": {Fixed: json.RawMessage(`"always"`)},
		"task": {From: TaskID}, "count": {From: "read.count"},
	}}
	prior := map[string]StepEvidence{
		"read":  {Output: `{"total":12.50,"count":3}`, Handoff: true},
		"write": {Output: "It is \"done\"."},
	}
	got, err := step.ToolInput(tool, "t_1", "app", json.RawMessage(`{"phone":"+598"}`), prior)
	if want := `{"count":"3","note":"always","phone":"+598","task":"t_1","text":"It is \"done\".","total":12.50}`; err != nil || string(got) != want {
		t.Fatalf("input = %s, %v, want %s", got, err, want)
	}
	if _, err := step.ToolInput(tool, "t_1", "app", nil, prior); err == nil || !strings.Contains(err.Error(), "phone has no value: nothing gave input.phone") {
		t.Errorf("missing value = %v", err)
	}
}

func TestToolInputMakesTheListOfAMail(t *testing.T) {
	tool := Tool{Kind: "mail", Inputs: []functions.Field{{Name: "to", Type: functions.Text}}}
	got, err := Step{With: map[string]Value{"to": {Fixed: json.RawMessage(`"a@x.test, b@x.test"`)}}}.ToolInput(tool, "", "", nil, nil)
	if want := `{"to":["a@x.test","b@x.test"]}`; err != nil || string(got) != want {
		t.Fatalf("input = %s, %v, want %s", got, err, want)
	}
}

func TestToolAnswer(t *testing.T) {
	tool := Tool{Outputs: []functions.Field{{Name: "id", Type: functions.Text}, {Name: "size", Type: functions.Integer}}}
	stops, goes := Step{Output: ToolOutput(tool, false)}, Step{GoOn: true, Output: ToolOutput(tool, true)}
	for name, tt := range map[string]struct {
		step    Step
		answer  string
		failure error
		want    string
	}{
		"stops":      {stops, `{"size":1,"id":"a"}`, nil, `{"id":"a","size":1}`},
		"half":       {stops, `{"id":"a"}`, nil, ""},
		"goes on":    {goes, `{"id":"a","size":1}`, nil, `{"id":"a","ok":true,"size":1}`},
		"has failed": {goes, "", errors.New("no signal"), `{"error":"no signal","ok":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tt.step.ToolAnswer(json.RawMessage(tt.answer), tt.failure)
			if string(got) != tt.want || (err != nil) != (tt.want == "") {
				t.Errorf("answer = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}
