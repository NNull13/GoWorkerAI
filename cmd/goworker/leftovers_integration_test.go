package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// TestDaemonEndsWhatAKilledDaemonLeft kills a daemon while a check runs. The
// next one must end that check before it works again.
// A daemon that starts after another one was killed ends what that one left
// running and goes on with its task by itself.
func TestDaemonGoesOnAfterAKill(t *testing.T) {
	d := startDaemonTest(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	d.check = []string{"/bin/sh", "-c", "[ -e '" + pidFile + "' ] && exit; echo $$ >'" + pidFile + ".new'; mv '" + pidFile + ".new' '" + pidFile + "'; sleep 300; :"}
	d.publish(t, "none", "demo", "Implement the request.")
	d.stop()

	kill := serveProcess(t, d.state)
	task := d.submit(t, "killed", "is checked when the daemon is killed")
	pid := waitForPID(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	waitForRecord(t, filepath.Join(d.state, "processes", strconv.Itoa(pid)))
	kill()
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the check ended with the daemon, so this test shows nothing: %v", err)
	}

	d.start(t)
	if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the check of the killed daemon still runs: %v", err)
	}
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
}

// serveProcess runs a daemon as a process of its own and returns, once it
// answers, a function that kills it without notice.
func serveProcess(t *testing.T, state string) (kill func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestCLIProcess$", "--", "--state-dir", state, "serve")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill = func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	t.Cleanup(kill)
	c := client.New(client.SocketPath(state))
	defer c.CloseIdleConnections()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := c.Hub(t.Context()); err == nil {
			return kill
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
	}
}

// waitForRecord waits until the daemon has written which process it started. One
// killed before that leaves its task to a person, which is another case.
func waitForRecord(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was not written", path)
		}
	}
}

func waitForPID(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(path); err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was not written", path)
		}
	}
}
