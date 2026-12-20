package main

import (
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestRequestChangesUsageErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.txt")
	large := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, []byte(strings.Repeat("x", tasks.MaxFeedbackBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	const hint = "usage: goworker request-changes ID --hash HASH"
	for _, tt := range []struct {
		name string
		args []string
		hint string
	}{
		{"no id", []string{"request-changes"}, hint},
		{"no hash", []string{"request-changes", "ap_0001", "--feedback", "x"}, hint},
		{"no feedback", []string{"request-changes", "ap_0001", "--hash", "h"}, hint},
		{"both feedback sources", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "x", "--feedback-file", empty}, hint},
		{"extra argument", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "x", "more"}, hint},
		{"blank feedback", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "  "}, "must not be empty"},
		{"blank file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", empty}, "must not be empty"},
		{"large file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", large}, "at most 8192 bytes"},
		{"missing file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", filepath.Join(dir, "absent")}, "absent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requireCLIFailure(t, 2, tt.hint, append([]string{"--state-dir", dir}, tt.args...)...)
		})
	}
}

func TestPrintDecisionHintsShowsRevisions(t *testing.T) {
	var out strings.Builder
	cli.PrintDecisionHints(&out, client.Approval{ID: "a_1", Hash: "abc", Revisions: 1, MaxRevisions: 2}, "--state-dir /s ")
	for _, want := range []string{
		"revisions: 1 of 2 requested",
		`changes: goworker --state-dir /s request-changes a_1 --hash abc --feedback "..."`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("hints = %q, missing %q", out.String(), want)
		}
	}
	out.Reset()
	cli.PrintDecisionHints(&out, client.Approval{ID: "a_1", Hash: "abc", Revisions: 2, MaxRevisions: 2}, "")
	if !strings.Contains(out.String(), "revisions: 2 of 2 requested") || strings.Contains(out.String(), "request-changes") {
		t.Errorf("hints at the limit = %q", out.String())
	}
}

// nextPending waits for a pending approval other than prior.
func (d *daemonTestClient) nextPending(t *testing.T, prior string) client.Approval {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var approvals []client.Approval
		d.call(t, http.MethodGet, "/approvals", nil, http.StatusOK, &approvals)
		if len(approvals) == 1 && approvals[0].ID != prior {
			return approvals[0]
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("no approval after %s", prior)
	return client.Approval{}
}

func TestCLIRequestChangesFlow(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "changes", "Review this request")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	first := d.pendingApproval(t, task.ID)
	if first.Revisions != 0 || first.MaxRevisions != 2 {
		t.Fatalf("first approval = %+v", first)
	}

	_, stderr := cliSuccess(t, append(state, "approvals", "show", first.ID)...)
	requireCLIHints(t, stderr,
		"revisions: 0 of 2 requested",
		"changes: goworker --state-dir "+cli.ShellQuote(d.state)+" request-changes "+first.ID+" --hash "+first.Hash+" --feedback \"...\"")
	requireCLIFailure(t, 4, "EVIDENCE_CHANGED", append(state, "request-changes", first.ID, "--hash", "stale", "--feedback", "x")...)
	if !cliJSON[client.Acceptance](t, append(state, "request-changes", first.ID, "--hash", first.Hash, "--feedback", "Rename the helper")...).Accepted {
		t.Fatal("request-changes did not report acceptance")
	}

	second := d.nextPending(t, first.ID)
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	if second.Revisions != 1 || second.MaxRevisions != 2 {
		t.Fatalf("second approval = %+v", second)
	}
	var stored client.Approval
	d.call(t, http.MethodGet, "/approvals/"+first.ID, nil, http.StatusOK, &stored)
	if stored.State != client.ApprovalChangesRequested || stored.Feedback != "Rename the helper" {
		t.Fatalf("first approval after the request = %+v", stored)
	}

	feedback := filepath.Join(d.repo, "feedback.txt")
	writeCLIFixture(t, feedback, []byte("Add a test.\n"))
	if !cliJSON[client.Acceptance](t, append(state, "request-changes", second.ID, "--hash", second.Hash, "--feedback-file", feedback)...).Accepted {
		t.Fatal("request-changes with a file did not report acceptance")
	}
	third := d.nextPending(t, second.ID)
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)

	// Two revisions used: a third request is a conflict and the approval stays pending.
	requireCLIFailure(t, 4, "REVISION_LIMIT", append(state, "request-changes", third.ID, "--hash", third.Hash, "--feedback", "Once more")...)
	if still := d.pendingApproval(t, task.ID); still.ID != third.ID || still.Revisions != 2 {
		t.Fatalf("approval after the refusal = %+v", still)
	}
	if !cliJSON[client.Acceptance](t, append(state, "approve", third.ID, "--hash", third.Hash)...).Accepted {
		t.Fatal("approve did not report acceptance")
	}
	d.awaitTask(t, task.ID, client.TaskSucceeded)
}

func TestRequestChangesLegacyApproveBodyStillWorks(t *testing.T) {
	d := startDaemonTest(t)
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "legacy", "Review this request")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	approval := d.pendingApproval(t, task.ID)
	d.call(t, http.MethodPost, "/approvals/"+approval.ID, map[string]any{
		"approve": true, "decision": "request_changes", "hash": approval.Hash, "feedback": "x",
	}, http.StatusBadRequest, nil)
	d.call(t, http.MethodPost, "/approvals/"+approval.ID, client.DecideApprovalRequest{Approve: true, Hash: approval.Hash}, http.StatusOK, nil)
	d.awaitTask(t, task.ID, client.TaskSucceeded)
}

func TestReadFeedbackFromStdin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "in.txt")
	writeCLIFixture(t, path, []byte("from stdin\n"))
	stdin, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	original := os.Stdin
	defer func() { os.Stdin = original }()
	os.Stdin = stdin
	got, err := cli.ReadFeedback("-")
	if err != nil || got != "from stdin\n" {
		t.Fatalf("cli.ReadFeedback(-) = %q, %v", got, err)
	}
}
