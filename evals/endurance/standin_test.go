//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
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

func TestStandInDoesParts(t *testing.T) {
	for _, tt := range []struct{ name, prompt, answer, file string }{
		{"split", splitPrompt, `{\"parts\":[{\"brief\":\"Write the file of endurance job p1-000042-1.\",\"summary\":\"endurance job p1-000042-1\"}`, ""},
		{"sent part", "Go. endurance job p1-000042-2.", "Wrote the file", "p1-000042-2"},
		{"branch", "Do part 2 of the job.", "Wrote the file", "p1-000042-2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			prompt := tt.prompt
			if tt.name != "sent part" {
				prompt += " endurance job p1-000042."
			}
			for {
				var out bytes.Buffer
				faults := t.TempDir()
				standIn(faults, []string{"-p"}, strings.NewReader(prompt), &out)
				if recorded, err := os.ReadDir(faults); err != nil {
					t.Fatal(err)
				} else if len(recorded) > 0 {
					continue // it failed on purpose
				}
				if !strings.Contains(out.String(), tt.answer) {
					t.Errorf("answer = %s", out.String())
				}
				break
			}
			files, err := filepath.Glob("done/*")
			if err != nil || len(files) > 1 || tt.file != "" && !slices.Contains(files, jobFile(tt.file)) || tt.file == "" && len(files) > 0 {
				t.Errorf("files = %v, %v, want %q", files, err, tt.file)
			}
		})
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
