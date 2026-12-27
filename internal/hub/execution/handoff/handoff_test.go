package handoff

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func verdictSchema() workflows.Output {
	return workflows.Output{MaxBytes: 128, Fields: []workflows.Input{
		{Name: "verdict", Type: workflows.InputString, Required: true, MaxBytes: 16, Enum: []string{"ok", "fail"}},
		{Name: "count", Type: workflows.InputInteger},
	}}
}

func TestExtract(t *testing.T) {
	long := strings.Repeat("x", 200)
	for _, tt := range []struct {
		name, report, want, err string
	}{
		{"last block wins", "a\n```json\n{\"verdict\":\"fail\"}\n```\nb\n```json\n{\"count\": 3, \"verdict\":\"ok\"}\n```\n",
			`{"count":3,"verdict":"ok"}`, ""},
		{"whole report", ` {"verdict": "ok"} `, `{"verdict":"ok"}`, ""},
		{"block beats whole", "```json\n{\"verdict\":\"ok\"}\n```", `{"verdict":"ok"}`, ""},
		{"missing required", "```json\n{\"count\":1}\n```", "", "handoff invalid: handoff.verdict: required input is missing"},
		{"unknown field", "```json\n{\"verdict\":\"ok\",\"extra\":1}\n```", "", "handoff invalid: handoff.extra:"},
		{"enum violation", "```json\n{\"verdict\":\"maybe\"}\n```", "", "handoff invalid: handoff.verdict: must be one of"},
		{"not json", "all done", "", "handoff invalid:"},
		{"unclosed block", "```json\n{\"verdict\":\"ok\"}", "", "handoff invalid:"},
		{"oversize", "```json\n{\"verdict\":\"ok\",\"pad\":\"" + long + "\"}\n```", "", "handoff exceeds 128 bytes"},
		{"oversize whole", `{"verdict":"ok","pad":"` + long + `"}`, "", "handoff exceeds 128 bytes"},
		{"empty report", "", "", "handoff invalid: the report has no final json block"},
		{"empty block", "```json\n```", "", "handoff invalid: handoff.verdict: required input is missing"},
		{"array block", "```json\n[1]\n```", "", "handoff invalid: handoff: payload must be a JSON object"},
		{"text after the object in the block", "```json\n{\"verdict\":\"ok\"} thanks\n```", "", "handoff invalid: handoff: unexpected data after"},
		{"duplicate key", "```json\n{\"verdict\":\"ok\",\"verdict\":\"fail\"}\n```", "", "handoff invalid: handoff.verdict: key is defined more than once"},
		{"object inside prose", `Result: {"verdict":"ok"}`, "", "handoff invalid: the report has no final json block"},
		{"untagged block", "```\n{\"verdict\":\"ok\"}\n```", "", "handoff invalid: the report has no final json block"},
		{"windows line ends", "done\r\n```json\r\n{\"verdict\":\"ok\"}\r\n```\r\n", `{"verdict":"ok"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := Extract(tt.report, verdictSchema(), false)
			if tt.err != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.err) {
					t.Fatalf("error = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || string(got) != tt.want {
				t.Fatalf("handoff = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

func TestExtractNeverTruncates(t *testing.T) {
	out := workflows.Output{Fields: []workflows.Input{{Name: "text", Type: workflows.InputString, MaxBytes: 64}}}
	if _, _, err := Extract(`{"text":"`+strings.Repeat("y", 65)+`"}`, out, false); err == nil || !strings.Contains(err.Error(), "more than max_bytes") {
		t.Fatalf("error = %v", err)
	}
	exact := strings.Repeat("y", 64)
	if got, _, err := Extract(`{"text":"`+exact+`"}`, out, false); err != nil || !strings.Contains(string(got), exact) {
		t.Fatalf("handoff = %s, %v", got, err)
	}
}

func TestFakeTypedHandoff(t *testing.T) {
	out := workflows.Output{Fields: []workflows.Input{
		{Name: "verdict", Type: workflows.InputString, Required: true, MaxBytes: 8, Enum: []string{"ok", "fail"}},
		{Name: "text", Type: workflows.InputString, Required: true, MaxBytes: 8},
		{Name: "count", Type: workflows.InputInteger, Required: true},
		{Name: "passed", Type: workflows.InputBoolean, Required: true},
		{Name: "amount", Type: workflows.InputDecimal, Required: true},
	}}
	var report string
	result, err := fake.New(fake.Config{}).Run(t.Context(), agents.Step{Output: &out}, func(e agents.Event) {
		if e.Kind == agents.EventMessage {
			report = e.Text
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := Extract(report, out, false)
	if err != nil || string(got) != `{"amount":0,"count":0,"passed":false,"text":"fake","verdict":"ok"}` {
		t.Fatalf("handoff %s: %v", got, err)
	}
	if report != result.Message {
		t.Fatalf("report differs from message")
	}
}
