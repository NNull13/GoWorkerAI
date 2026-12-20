package main

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"path/filepath"
)

func TestUsageInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"usage", "extra"}, {"usage", "--days", "-1"}, {"usage", "--days", "x"}, {"usage", "--bogus"}} {
		requireCLIFailure(t, 2, "usage: goworker usage [--days N]", append([]string{"--state-dir", dir}, args...)...)
	}
}

func TestUsageReportsAttemptsAndKeepsUnknownDistinct(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	// The fake agent reports tokens but no cost.
	task := d.submit(t, "known", "Report usage")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	cliJSON[client.Acceptance](t, append(state, "cancel", task.ID)...)
	d.awaitTask(t, task.ID, client.TaskCancelled)

	// An adapter that cannot report usage is simulated in the store while the daemon is down.
	d.stop()
	store, err := sqlite.Open(filepath.Join(d.state, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	revision, err := store.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Submit(t.Context(), revision.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordStepUsage(t.Context(), claimed.ID, claimed.AttemptID, storage.StepUsage{
		Step: 0, StepID: "implement", Member: "fake", Profile: "fake", Provider: "fake", StartedAt: time.Now(), Duration: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(t.Context(), claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	d.start(t)

	report := cliJSON[client.UsageReport](t, append(state, "usage", "--days", "3")...)
	if report.Days != 3 || len(report.Attempts) != 2 || len(report.Totals) != 1 {
		t.Fatalf("report = %+v", report)
	}
	known, unknown := report.Attempts[0], report.Attempts[1]
	if known.TaskID != task.ID || known.Attempt != 1 || known.TokensIn == nil || *known.TokensIn <= 0 || known.CostMicroUSD != nil {
		t.Errorf("known attempt = %+v", known)
	}
	if unknown.TaskID != claimed.ID || unknown.TokensIn != nil || unknown.TokensOut != nil || unknown.CostMicroUSD != nil {
		t.Errorf("unknown attempt = %+v", unknown)
	}
	total := report.Totals[0]
	if total.Attempts != 2 || total.UnknownAttempts != 1 || total.UnknownCostAttempts != 2 || total.TokensIn != *known.TokensIn ||
		total.Profile != "fake" || total.Provider != "fake" || total.Day != known.StartedAt.UTC().Format(time.DateOnly) {
		t.Errorf("totals = %+v", total)
	}
	if def := cliJSON[client.UsageReport](t, append(state, "usage")...); def.Days != 7 || len(def.Attempts) != 2 {
		t.Errorf("default report = %+v", def)
	}
}
