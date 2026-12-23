package hub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func TestRepairOutput(t *testing.T) {
	noise := strings.Repeat("{\"manifest\":\"/tmp/goworker.yaml\"}\n", 300)
	const goFail = "--- FAIL: TestApply (0.25s)\n    main_test.go:1177: revision stayed\n"
	const end = "FAIL example.org/app 1.2s\n"
	for _, tt := range []struct {
		name, body string
		want       []string // in this order
		exact      bool     // the end of the output is all there is
	}{
		{"short output", goFail + end, nil, true},
		{"failure before a long output", "ok example.org/client\n" + goFail + noise + end, []string{"Lines that report a failure:\n" + goFail, "End of the output:\n"}, false},
		{"other tools", noise + "src/app.ts(3,1): error TS2304: Cannot find name 'x'.\n" + noise + "not ok 3 - parses\n" + noise,
			[]string{"error TS2304", "…\nnot ok 3 - parses\n", "End of the output:\n"}, false},
		{"nothing reports a failure", noise + noise, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			log := "adapter: command\nargv: [\"check\"]\nprompt: 0 bytes\n---\n" + tt.body + "\n---\nstatus: exit status 1\n"
			if err := os.WriteFile(filepath.Join(state, "check.log"), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			failed := &checkFailure{ExitCode: 1}
			failed.Log, failed.Output = "check.log", process.Clip(tt.body, process.OutputLimit)
			got := New(Deps{StateDir: state}).repairOutput(failed)
			if tt.exact && got != failed.Output {
				t.Errorf("output = %q, want only the end", got)
			}
			rest := got
			for _, want := range tt.want {
				_, after, found := strings.Cut(rest, want)
				if !found {
					t.Fatalf("output lacks %q after the previous ones:\n%s", want, got)
				}
				rest = after
			}
			if !strings.HasSuffix(got, failed.Output) {
				t.Error("output does not finish with the end of the check")
			}
		})
	}
}

func TestRepairOutputWithoutLog(t *testing.T) {
	failed := &checkFailure{ExitCode: 1}
	failed.Log, failed.Output = "missing.log", "the end"
	if got := New(Deps{StateDir: t.TempDir()}).repairOutput(failed); got != "the end" {
		t.Errorf("output = %q, want the end", got)
	}
}

func TestFailureExcerptIsBounded(t *testing.T) {
	got := failureExcerpt("error: " + strings.Repeat("é", failureLineLimit) + "\n" + strings.Repeat("error: again\n", failureLimit))
	first, _, _ := strings.Cut(got, "\n")
	if len(got) > failureLimit || len(first) > failureLineLimit+len("…") || !strings.HasSuffix(first, "é…") {
		t.Errorf("%d bytes, first line of %d bytes: %q", len(got), len(first), first)
	}
}
