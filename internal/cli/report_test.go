package cli

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

var updateReportGolden = flag.Bool("update", false, "rewrite golden files")

// The input is the JSON golden of the hub report, so the table covers the wire shape.
func TestFormatReportGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "hub", "testdata", "report.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report client.TaskReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	got := FormatReport(report)
	path := filepath.Join("testdata", "report_table.golden")
	if *updateReportGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != got {
		t.Fatalf("table differs from %s (run go test -run Golden -update): %v\n%s", path, err, got)
	}
}

func TestReportCommandUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"--json"}, {"a", "b"}, {"--bogus", "a"}} {
		if err := ReportCommand(t.Context(), nil, args, os.Stdout); ExitStatus(err) != 2 {
			t.Errorf("report %q error = %v, want usage exit code", args, err)
		}
	}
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
