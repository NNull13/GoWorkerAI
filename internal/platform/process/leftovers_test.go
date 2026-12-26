//go:build unix

package process

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEndLeftovers(t *testing.T) {
	for _, tt := range []struct {
		name      string
		record    func(started string) string
		written   time.Duration // when the record was written, from the start of the process
		wantEnd   bool
		uncertain bool
	}{
		{"the recorded process", func(started string) string { return started }, 0, true, false},
		{"another process with its number", func(started string) string { return started + "0" }, 0, false, false},
		{"an unfinished record", func(string) string { return "" }, 0, true, false},
		{"an unfinished record on a busy machine", func(string) string { return "" }, 5 * time.Second, true, false},
		{"an unfinished record from before the process", func(string) string { return "" }, -time.Minute, false, true},
		{"an unfinished record from long after the start", func(string) string { return "" }, time.Minute, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "processes")
			if err := EndLeftovers(dir); err != nil {
				t.Fatalf("without records: %v", err)
			}
			cmd := exec.Command("sleep", "60")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			written := time.Now().Add(tt.written)
			ended := make(chan struct{})
			go func() { _ = cmd.Wait(); close(ended) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
			started, err := startedAt(cmd.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, strconv.Itoa(cmd.Process.Pid))
			if err := os.WriteFile(path, []byte(tt.record(started)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, written, written); err != nil {
				t.Fatal(err)
			}

			if err := EndLeftovers(dir); errors.Is(err, ErrUncertain) != tt.uncertain || !tt.uncertain && err != nil {
				t.Fatalf("EndLeftovers = %v, want uncertain %t", err, tt.uncertain)
			}
			if gone := groupGone(cmd.Process.Pid); gone != tt.wantEnd {
				t.Errorf("process ended = %t, want %t", gone, tt.wantEnd)
			}
			if _, err := os.Stat(path); os.IsNotExist(err) == tt.uncertain {
				t.Errorf("record after the end: %v, want it to stay only when uncertain", err)
			}
		})
	}
}

func TestRunRecordsItsGroupWhileItLives(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	// The child waits for its own record, so the test does not depend on time.
	script := `until [ -s "` + dir + `/$$" ]; do sleep 0.01; done; echo $$; cat "` + dir + `/$$"`
	o, err := Run(WithRecords(t.Context(), dir), Spec{Argv: []string{"/bin/sh", "-c", script}, Stdout: &out, Timeout: 10 * time.Second})
	if err != nil || o.Err() != nil || o.ExitCode() != 0 {
		t.Fatalf("run = %s, %v", o.Status(), err)
	}
	if pid, started, _ := strings.Cut(out.String(), "\n"); pid == "" || started == "" {
		t.Errorf("record = %q, want a process and its start", out.String())
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("records after the run = %v, %v", left, err)
	}
}

func TestRunKeepsTheRecordOfAGroupThatMayLive(t *testing.T) {
	original := groupGone
	groupGone = func(int) bool { return false }
	t.Cleanup(func() { groupGone = original })
	dir := t.TempDir()
	o, err := Run(WithRecords(context.Background(), dir), Spec{Argv: []string{"/bin/sh", "-c", ":"}, TermGrace: time.Millisecond, KillWait: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 || o.Err() == nil {
		t.Errorf("records = %v, %v; outcome %v", left, err, o.Err())
	}
}
