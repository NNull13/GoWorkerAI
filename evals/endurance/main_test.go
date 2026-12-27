//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for the agent CLI, as the program does.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == standInName {
		main()
	}
	os.Exit(m.Run())
}

// A short run keeps the program working; it proves nothing about the daemon.
func TestShortRun(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a daemon for some seconds")
	}
	var out bytes.Buffer
	args := []string{"-duration", "2s", "-jobs", "4", "-kills", "3", "-every", "500ms", "-stall", "1m", "-out", filepath.Join(t.TempDir(), "report.json")}
	if err := command(t.Context(), args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "kills      3, 2 while a task waited for others\n") {
		t.Errorf("report:\n%s", out.String())
	}
}

func TestCommandRefusesBadArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"extra"}, {"-duration", "0s"}, {"-jobs", "0"}, {"-kills", "-1"}, {"-every", "0s"}, {"-stall", "0s"}} {
		if err := command(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestKillTimes(t *testing.T) {
	t.Parallel()
	times := killTimes(50, time.Hour)
	if len(times) != 50 || !slices.IsSorted(times) || times[0] < 0 || times[49] >= time.Hour {
		t.Errorf("times = %v", times)
	}
}
