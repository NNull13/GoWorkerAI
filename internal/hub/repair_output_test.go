package hub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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

func TestFailureExcerpt(t *testing.T) {
	const compile = "# example.org/app\n./app.go:5:2: undefined: missing\n"
	const goFail = "--- FAIL: TestApply (0.25s)\n    main_test.go:1177: revision stayed\n"
	logs := strings.Repeat("cleanup failed: no such file "+strings.Repeat("x", 200)+"\n", 40)
	quiet := strings.Repeat("ok\n", failureLines)
	for _, tt := range []struct {
		name, output string
		want         []string
	}{
		{"a named test before the noise of its logs", logs + quiet + goFail + quiet, []string{goFail}},
		{"a package that does not compile", logs + quiet + compile, []string{compile}},
		{"two tools, in their order", "app.ts(3,1): error TS2304: no name\n" + quiet + quiet + "not ok 3 - parses\n", []string{"error TS2304", "…\nnot ok 3"}},
		{"a compiler that only gives the place", "src/app.c:3:1: expected ';'\n", []string{"expected ';'"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := failureExcerpt(tt.output, 2048)
			if len(got) > 2048 {
				t.Errorf("%d bytes, want at most 2048", len(got))
			}
			rest := got
			for _, want := range tt.want {
				_, after, found := strings.Cut(rest, want)
				if !found {
					t.Fatalf("excerpt lacks %q after the previous ones:\n%s", want, got)
				}
				rest = after
			}
		})
	}
}

func TestFailureExcerptIsBounded(t *testing.T) {
	got := failureExcerpt("error: "+strings.Repeat("é", failureLineLimit)+"\n"+strings.Repeat("error: again\n", failureLimit), failureLimit)
	first, _, _ := strings.Cut(got, "\n")
	if len(got) > failureLimit || len(first) > failureLineLimit+len("…") || !strings.HasSuffix(first, "é…") {
		t.Errorf("%d bytes, first line of %d bytes: %q", len(got), len(first), first)
	}
}

// writeCheckLog writes the log of a check that printed body and returns a hub
// that reads it, with its path.
func writeCheckLog(t *testing.T, body string) (*Hub, string) {
	t.Helper()
	state := t.TempDir()
	log := "adapter: command\nargv: [\"check\"]\nprompt: 0 bytes\n---\n" + body + "\n---\nstatus: exit status 1\n"
	if err := os.WriteFile(filepath.Join(state, "check.log"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(Deps{StateDir: state}), "check.log"
}

func TestKeepOutput(t *testing.T) {
	const goFail = "--- FAIL: TestApply (0.25s)\n    main_test.go:1177: revision stayed\n"
	noise := strings.Repeat("{\"manifest\":\"/tmp/goworker.yaml\"}\n", 300)
	multibyte := strings.Repeat("ñandú€\n", 600)
	tests := []struct {
		name, body string
		kept       bool     // the failure lines go first
		want       []string // in this order
	}{
		{"failure at the start of a long output", goFail + noise, true, []string{failureHeading + goFail, endHeading}},
		{"short output", goFail + "FAIL\n", false, nil},
		{"long output without a failure line", noise, false, nil},
		{"multibyte text", "error: " + multibyte + goFail + multibyte, true, []string{failureHeading + "error: ñandú€", endHeading}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, rel := writeCheckLog(t, tt.body)
			end := process.Clip(tt.body, process.OutputLimit)
			got := h.keepOutput(rel, end)
			if !tt.kept {
				if got != end {
					t.Fatalf("output = %q, want the end as it was", got)
				}
				return
			}
			if len(got) > process.OutputLimit || !utf8.ValidString(got) {
				t.Errorf("output has %d bytes, valid UTF-8 %t, want at most %d", len(got), utf8.ValidString(got), process.OutputLimit)
			}
			first, _, _ := strings.Cut(got, endHeading)
			if len(first)+len(endHeading) > process.OutputLimit/2 {
				t.Errorf("failure lines take %d bytes, want at most %d", len(first)+len(endHeading), process.OutputLimit/2)
			}
			rest := got
			for _, want := range tt.want {
				_, after, found := strings.Cut(rest, want)
				if !found {
					t.Fatalf("output lacks %q after the previous ones:\n%s", want, got)
				}
				rest = after
			}
			_, tail, _ := strings.Cut(got, endHeading)
			if len(tail) < process.OutputLimit/2 || !strings.HasSuffix(end, strings.TrimPrefix(tail, "…")) {
				t.Errorf("the end of the output has %d bytes, want at least half of the limit and the tail of the output", len(tail))
			}
		})
	}
}

func TestRepairOutputDoesNotRepeatTheShortExcerpt(t *testing.T) {
	const goFail = "--- FAIL: TestApply (0.25s)\n    main_test.go:1177: revision stayed\n"
	body := goFail + strings.Repeat("noise\n", 1000) + strings.Repeat("error: later\n", 3) + strings.Repeat("noise\n", 600)
	h, rel := writeCheckLog(t, body)
	failed := &checkFailure{ExitCode: 1}
	failed.Log, failed.Output = rel, h.keepOutput(rel, process.Clip(body, process.OutputLimit))
	if !strings.HasPrefix(failed.Output, failureHeading) {
		t.Fatalf("kept output = %q, want the failure lines first", failed.Output)
	}
	got := h.repairOutput(failed)
	for _, heading := range []string{failureHeading, endHeading} {
		if n := strings.Count(got, heading); n != 1 {
			t.Errorf("%d times %q in the repair output, want 1:\n%s", n, heading, got)
		}
	}
	_, end, _ := strings.Cut(failed.Output, endHeading)
	if !strings.HasSuffix(got, "\n"+endHeading+end) || !strings.Contains(got, "error: later") {
		t.Errorf("repair output = %q, want the larger excerpt and the end", got)
	}
}
