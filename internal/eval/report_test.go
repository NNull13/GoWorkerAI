package eval

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportMatchesGolden(t *testing.T) {
	t.Parallel()
	const golden = "testdata/report.golden"
	var out bytes.Buffer
	if err := Run(t.Context(), Deps{}, []string{"report", "testdata/results.jsonl"}, &out); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Errorf("report differs from %s:\n%s", golden, out.String())
	}
}

func TestReportJoinsFilesAndLinksFromItsOwnDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	line := `{"case":"c","outcome":"correct","label":"LABEL","task":"t_1","task_report":"r-tasks/c.txt"}` + "\n"
	writeFiles(t, dir, map[string]string{
		"raw/team.jsonl": strings.Replace(line, "LABEL", "team", 1), "raw/solo.jsonl": strings.Replace(line, "LABEL", "solo", 1), "docs/x": "",
	})
	target := filepath.Join(dir, "docs", "report.md")
	args := []string{"report", filepath.Join(dir, "raw", "team.jsonl"), "--out", target, filepath.Join(dir, "raw", "solo.jsonl")}
	if err := Run(t.Context(), Deps{}, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Case | Expects | team | solo |", "(<../raw/r-tasks/c.txt>)"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
}

func TestReportRefusesFilesWithoutRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"empty.jsonl": "", "bad.jsonl": "{}"})
	for name, want := range map[string]string{"empty.jsonl": "no runs", "bad.jsonl": "bad.jsonl: line 1", "missing.jsonl": "missing.jsonl"} {
		if err := Run(t.Context(), Deps{}, []string{"report", filepath.Join(dir, name)}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
	}
}

func TestMedian(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		walls []int64
		want  int64
	}{{nil, 0}, {[]int64{5}, 5}, {[]int64{9, 1, 5}, 5}, {[]int64{4, 1, 2, 9}, 3}} {
		if got := (totals{walls: tt.walls}).medianMS(); got != tt.want {
			t.Errorf("median of %v = %d, want %d", tt.walls, got, tt.want)
		}
	}
}
