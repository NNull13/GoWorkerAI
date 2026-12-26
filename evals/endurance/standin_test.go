//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandIn(t *testing.T) {
	workspace, faults := filepath.Join(t.TempDir(), "t_0007"), t.TempDir()
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	var out bytes.Buffer
	if code := standIn(faults, []string{"--version"}, strings.NewReader(""), &out); code != 0 || out.String() != "9.9.9 (Claude Code)\n" {
		t.Errorf("--version = %d, %q", code, out.String())
	}
	if code := standIn(faults, []string{"-p"}, strings.NewReader("no job"), &out); code != 1 {
		t.Errorf("a prompt without a job ended with %d", code)
	}
	out.Reset()
	code := standIn(faults, []string{"-p"}, strings.NewReader("Write the file of endurance job p1-000042."), &out)
	if data, err := os.ReadFile(jobFile("p1-000042")); err != nil || string(data) != "p1-000042\n" {
		t.Errorf("file of the job = %q, %v", data, err)
	}
	recorded, err := os.ReadDir(faults)
	if err != nil {
		t.Fatal(err)
	}
	right := strings.Contains(out.String(), "Wrote the file")
	if right == (len(recorded) > 0) || right && code != 0 {
		t.Errorf("exit %d with the faults %v: %s", code, recorded, out.String())
	}
}

func TestPickFault(t *testing.T) {
	t.Parallel()
	got := map[string]int{}
	for roll := range 100 {
		got[pickFault(roll)]++
	}
	for _, f := range faultChance {
		if got[f.fault] != f.percent {
			t.Errorf("%s has %d%%, want %d%%", f.fault, got[f.fault], f.percent)
		}
	}
	if got[""] == 0 {
		t.Error("every invocation fails")
	}
}
