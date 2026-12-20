package main

import (
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestWatchTerminalExitCodes(t *testing.T) {
	for status, want := range map[client.TaskStatus]int{
		client.TaskSucceeded:   0,
		client.TaskFailed:      10,
		client.TaskCancelled:   11,
		client.TaskInterrupted: 12,
	} {
		err := cli.WatchResult(client.Task{Status: status, Reason: "test reason"})
		got := 0
		if err != nil {
			got = cli.ExitStatus(err)
		}
		if got != want {
			t.Errorf("%s exit code = %d, want %d", status, got, want)
		}
		if err != nil && err.Error() != "test reason" {
			t.Errorf("%s error = %v", status, err)
		}
	}
}
