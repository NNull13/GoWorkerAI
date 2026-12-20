package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestDaemonDeliversApprovedEvidence(t *testing.T) {
	for _, collision := range []bool{false, true} {
		name := "success"
		if collision {
			name = "branch exists"
		}
		t.Run(name, func(t *testing.T) {
			d := startDaemonTest(t)
			d.check = []string{"/bin/sh", "-c", "echo approved > approved.txt"}
			d.publish(t, "none", "demo", "Implement the request.")
			task := d.submit(t, "delivery", "deliver the result")
			d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
			approval := d.pendingApproval(t, task.ID)
			branch := "goworker/" + task.ID
			git := func(args ...string) []byte {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = d.repo
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
				return out
			}
			if collision {
				git("branch", branch)
			}
			d.call(t, http.MethodPost, "/approvals/"+approval.ID,
				client.DecideApprovalRequest{Approve: true, Hash: approval.Hash}, http.StatusOK, nil)
			workspace := filepath.Join(d.state, "workspaces", task.ID)
			if collision {
				finished := d.awaitTask(t, task.ID, client.TaskInterrupted)
				if finished.Delivery != nil || !strings.Contains(finished.Reason, "deliver: git update-ref") {
					t.Fatalf("interrupted task = %+v", finished)
				}
				if !bytes.Equal(git("rev-parse", branch), git("rev-parse", "HEAD")) {
					t.Fatal("delivery moved the existing branch")
				}
				if got, err := os.ReadFile(filepath.Join(workspace, "approved.txt")); err != nil || string(got) != "approved\n" {
					t.Fatalf("retained worktree file = %q, %v", got, err)
				}
				return
			}
			finished := d.awaitTask(t, task.ID, client.TaskSucceeded)
			if finished.Delivery == nil || finished.Delivery.Branch != branch ||
				finished.Delivery.Commit != strings.TrimSpace(string(git("rev-parse", branch))) {
				t.Fatalf("successful task delivery = %+v", finished.Delivery)
			}
			if _, err := os.Stat(workspace); !os.IsNotExist(err) {
				t.Fatalf("delivered worktree still exists: %v", err)
			}
			var subject tasks.Subject[workflows.StepEvidence]
			if err := json.Unmarshal(approval.Subject, &subject); err != nil {
				t.Fatal(err)
			}
			reportRel := subject.Evidence[len(subject.Evidence)-1].Report
			if filepath.IsAbs(reportRel) {
				t.Fatalf("report path must be state-relative: %q", reportRel)
			}
			evidence, err := os.ReadFile(filepath.Join(d.state, filepath.FromSlash(reportRel)))
			if err != nil {
				t.Fatal(err)
			}
			if diff := git("diff", "HEAD", branch, "--binary"); !bytes.Equal(diff, evidence) {
				t.Fatalf("branch diff = %q; approved evidence = %q", diff, evidence)
			}
		})
	}
}
