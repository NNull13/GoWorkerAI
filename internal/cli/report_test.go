package cli

import (
	_ "embed"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	hubtestdata "github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest/testdata"
)

var updateReportGolden = flag.Bool("update", false, "rewrite golden files")

//go:embed testdata/report_table.golden
var reportTable string

// The input is the JSON golden of the hub report, so the table covers the wire shape.
func TestFormatReportGolden(t *testing.T) {
	var report client.TaskReport
	if err := json.Unmarshal(hubtestdata.Report, &report); err != nil {
		t.Fatal(err)
	}
	got := FormatReport(report)
	const path = "testdata/report_table.golden"
	if *updateReportGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if reportTable != got {
		t.Fatalf("table differs from %s (run go test -run Golden -update):\n%s", path, got)
	}
}

func TestReportCommandUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"--json"}, {"a", "b"}, {"--bogus", "a"}} {
		if err := ReportCommand(t.Context(), nil, args, os.Stdout); ExitStatus(err) != 2 {
			t.Errorf("report %q error = %v, want usage exit code", args, err)
		}
	}
}

func TestReportActionTextAndJSON(t *testing.T) {
	const wire = `{"task":{"id":"t_0001"},"actions":[{"step":1,"step_id":"notify","name":"send_mail","result":"done","output":"{\"url\":\"https://git.test/o/r/pull/1\"}","output_truncated":true,"decided_by":{"kind":"operator"},"attempts":[{"result":"failed","reason":"server refused"},{"result":"done","destination":"hooks.example.com","data":"{\"message\":\"corrected\"}","corrected":true,"data_truncated":true}]}]}`
	var fixture client.TaskReport
	if err := json.Unmarshal([]byte(wire), &fixture); err != nil {
		t.Fatal(err)
	}
	text := FormatReport(fixture)
	for _, want := range []string{"ACTIONS", "notify (send_mail): done, 2 attempt(s)", "Decided by: operator",
		"Attempt 1: failed", "server refused", "Destination: hooks.example.com", "Output [truncated]:", "https://git.test/o/r/pull/1", `Corrected data [truncated]: {"message":"corrected"}`} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	t.Run("json over socket", func(t *testing.T) {
		c, _ := startRecordingDaemon(t, map[string]canned{"GET /tasks/t_0001/report": {body: wire}})
		var out strings.Builder
		if err := ReportCommand(t.Context(), c, []string{"t_0001", "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		var report client.TaskReport
		if err := json.Unmarshal([]byte(out.String()), &report); err != nil || len(report.Actions) != 1 || len(report.Actions[0].Attempts) != 2 ||
			!report.Actions[0].OutputTruncated || !strings.Contains(report.Actions[0].Output, "https://git.test/o/r/pull/1") ||
			!report.Actions[0].Attempts[1].Corrected || !report.Actions[0].Attempts[1].DataTruncated {
			t.Fatalf("action report JSON = %s, error = %v", out.String(), err)
		}
	})
}

func TestFormatReportEscapesControlsAndKeepsEveryLine(t *testing.T) {
	report := client.TaskReport{
		Task:       client.ReportTask{ID: "t_0001", Status: client.TaskFailed, Reason: "bad\x1b[2Jreason"},
		Brief:      "first line\nsecond line\x07",
		Choices:    []client.ReportChoice{{ID: "t_0002", Workflow: "w", Touches: "a/\nb/\n", Brief: "child\nbrief"}},
		Handoffs:   []client.ReportHandoff{{StepID: "s", Kind: "report", Excerpt: "one\r\ntwo\x1b]0;title\x07\n\u202eevil", Truncated: true}},
		Approvals:  []client.ReportApproval{{ID: "a_1", State: client.ApprovalChangesRequested, Feedback: "fix\nthis", Reason: "r\x00"}},
		OutOfScope: []client.ReportNote{{Source: "note", Text: "x\ny"}},
	}
	got := FormatReport(report)
	for _, r := range got {
		if r != '\n' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\u202e') {
			t.Fatalf("control character %U in output:\n%q", r, got)
		}
	}
	for _, want := range []string{`bad\x1b[2Jreason`, "second line\\x07", "a/, b/", "child", "brief", "[truncated]", "    one\n    two", `\x1b]0;title\x07`, `\u202eevil`, "    fix\n    this", "    x\n    y"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestFormatReportReason(t *testing.T) {
	tests := []struct {
		name, reason, want string
	}{
		{"one line", "check_failed: step check failed", "  reason    check_failed: step check failed\n  parent"},
		{"one line with a break at the end", "one\n", "  reason    one\\n\n"},
		{"several lines", "check_failed: step check failed\nLines that report a failure:\n--- FAIL: TestX\n\x1b[2Jend",
			"\nFAILURE\n  Lines that report a failure:\n  --- FAIL: TestX\n  \\x1b[2Jend\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := client.TaskReport{Task: client.ReportTask{ID: "t_1", Status: client.TaskFailed, Reason: tt.reason}}
			got := FormatReport(report)
			if !strings.Contains(got, tt.want) {
				t.Errorf("report lacks %q:\n%s", tt.want, got)
			}
		})
	}
}
