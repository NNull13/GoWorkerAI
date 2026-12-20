package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestStorageInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"storage"},
		{"storage", "bogus"},
		{"storage", "stats", "extra"},
		{"storage", "prune", "extra"},
		{"storage", "prune", "--older-than", "not-a-duration"},
		{"storage", "prune", "--older-than", "-1h"},
		{"storage", "prune", "--max-bytes", "-5"},
		{"storage", "prune", "--max-bytes", "abc"},
		{"storage", "prune", "--bogus"},
	} {
		requireCLIFailure(t, 2, "usage: goworker storage", append([]string{"--state-dir", dir}, args...)...)
	}
}

func TestStorageStatsAndPruneCLI(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	task := d.submit(t, "prune-cli", "Create artifact files")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	cliJSON[client.Acceptance](t, append(state, "cancel", task.ID)...)
	d.awaitTask(t, task.ID, client.TaskCancelled)

	// Age the task's artifact files so --older-than matches them.
	taskDir := filepath.Join(d.state, "artifacts", task.ID)
	oldTime := time.Now().Add(-48 * time.Hour)
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			p := filepath.Join(taskDir, e.Name())
			if err := os.Chtimes(p, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
	}

	stats := cliJSON[client.StorageStats](t, append(state, "storage", "stats")...)
	if stats.FileCount == 0 || stats.EligibleBytes == 0 || stats.TotalBytes != stats.EligibleBytes || stats.ProtectedBytes != 0 {
		t.Fatalf("stats = %+v", stats)
	}

	dry := cliJSON[client.PruneResult](t, append(state, "storage", "prune", "--older-than", "24h", "--dry-run")...)
	if !dry.DryRun || dry.PrunedCount != stats.FileCount || dry.PrunedBytes != stats.EligibleBytes {
		t.Fatalf("dry prune = %+v", dry)
	}

	pruned := cliJSON[client.PruneResult](t, append(state, "storage", "prune", "--older-than", "24h")...)
	if pruned.DryRun || pruned.PrunedCount != stats.FileCount || pruned.RemainingBytes != 0 {
		t.Fatalf("prune = %+v", pruned)
	}

	after := cliJSON[client.StorageStats](t, append(state, "storage", "stats")...)
	if after.FileCount != 0 || after.TotalBytes != 0 {
		t.Fatalf("stats after prune = %+v", after)
	}
}
