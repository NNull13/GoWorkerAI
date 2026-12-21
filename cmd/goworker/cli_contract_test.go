package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

// TestCLIProcess lets the parent observe main's exit code and stderr.
func TestCLIProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[2] != "--" {
		return
	}
	os.Args = append([]string{"goworker"}, os.Args[3:]...)
	main()
	os.Exit(0)
}

func cliProcess(t *testing.T, wantCode int, args ...string) (stdout, stderr string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err = cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode || ctx.Err() != nil {
		t.Fatalf("%q: want exit %d, got %v (%v)\nstdout: %s\nstderr: %s",
			args, wantCode, cmd.ProcessState, err, &out, &diagnostic)
	}
	return out.String(), diagnostic.String()
}

func requireCLIFailure(t *testing.T, code int, hint string, args ...string) {
	t.Helper()
	stdout, stderr := cliProcess(t, code, args...)
	if stdout != "" || !strings.Contains(stderr, hint) {
		t.Fatalf("%q: stdout = %q, stderr = %q, want empty stdout and stderr containing %q", args, stdout, stderr, hint)
	}
}

func cliSuccess(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stderr = captureCLIStream(t, &os.Stderr, func() {
		stdout = captureStdout(t, func() {
			if err := run(ctx, args); err != nil {
				t.Fatalf("%q: exit %d: %v", args, cli.ExitStatus(err), err)
			}
		})
	})
	return stdout, stderr
}

func cliJSON[T any](t *testing.T, args ...string) T {
	t.Helper()
	stdout, stderr := cliSuccess(t, args...)
	if stderr != "" {
		t.Fatalf("%q: unexpected stderr: %s", args, stderr)
	}
	return decodeCLIJSON[T](t, stdout)
}

func decodeCLIJSON[T any](t *testing.T, stdout string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(stdout), &value); err != nil {
		t.Fatalf("stdout is not the expected JSON: %q: %v", stdout, err)
	}
	return value
}

func writeCLIFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCLIInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	manifest := writeDoctorManifest(t, dir, "fake", nil)
	for _, tt := range []struct {
		name string
		args []string
		hint string
	}{
		{"serve", []string{"serve", "extra"}, "usage: goworker [--state-dir DIR] serve"},
		{"init", []string{"init", "--unknown"}, "usage: goworker init"},
		{"config_validate", []string{"config", "validate", manifest, "extra"}, "usage: goworker config validate FILE"},
		{"config_apply", []string{"config", "apply", manifest}, "--expect REV|none|current"},
		{"config_show", []string{"config", "show", "extra"}, "usage: goworker config"},
		{"submit", []string{"submit", "demo", "--input", "-"}, "--project ID"},
		{"list", []string{"list", "extra"}, "invalid arguments for list"},
		{"status", []string{"status", "one", "two"}, "invalid arguments for status"},
		{"watch", []string{"watch"}, "usage: goworker watch TASK"},
		{"cancel", []string{"cancel"}, "invalid arguments for cancel"},
		{"resume", []string{"resume", "extra"}, "invalid arguments for resume"},
		{"doctor", []string{"doctor", manifest, "extra"}, "usage: goworker doctor [FILE]"},
		{"approvals_list", []string{"approvals", "list", "extra"}, "invalid arguments for approvals"},
		{"approvals_show", []string{"approvals", "show"}, "invalid arguments for approvals"},
		{"approve", []string{"approve", "a_0001"}, "--hash HASH"},
		{"reject", []string{"reject", "a_0001"}, "--reason REASON"},
		{"global_flag", []string{"--bogus", "list"}, "flag provided but not defined"},
		{"unknown_command", []string{"unknown"}, "unknown command: unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requireCLIFailure(t, 2, tt.hint, append([]string{"--state-dir", dir}, tt.args...)...)
		})
	}
}

func TestCLIContractSmoke(t *testing.T) {
	d := startDaemonTest(t) // The fixture starts and gracefully stops "goworker serve".
	state := []string{"--state-dir", d.state}
	offline := []string{"--state-dir", filepath.Join(d.state, "absent")}

	generated := cliJSON[struct {
		Manifest  string   `json:"manifest"`
		Project   string   `json:"project"`
		Workflows []string `json:"workflows"`
	}](t, append(offline, "init", "--dir", d.repo)...)
	root, err := filepath.EvalSymlinks(d.repo)
	if err != nil {
		t.Fatal(err)
	}
	if generated.Manifest != filepath.Join(root, "goworker.yaml") || generated.Project == "" ||
		!slices.Equal(generated.Workflows, []string{"fix-issue", "write-tests", "review-only"}) {
		t.Fatalf("init output = %+v", generated)
	}
	requireCLIFailure(t, 2, "--force", append(offline, "init", "--dir", d.repo)...)
	stdout, stderr := cliProcess(t, 0, append(offline, "config", "validate", generated.Manifest)...)
	if stderr != "" || !decodeCLIJSON[map[string]bool](t, stdout)["valid"] {
		t.Fatalf("config validate: stdout = %q, stderr = %q", stdout, stderr)
	}

	manifest := filepath.Join(d.repo, "fixture.yaml")
	d.check = []string{"/bin/sh", "-c", "echo 'Smoke test passed.' > smoke-result.txt"}
	writeCLIFixture(t, manifest, d.manifest(t, "demo", "Implement the request."))
	revision := cliJSON[map[string]string](t, append(state, "config", "apply", manifest, "--expect", "current")...)["revision"]
	shown := cliJSON[struct {
		Revision string `json:"revision"`
		Config   struct {
			Projects map[string]struct {
				Root string `json:"root"`
			} `json:"projects"`
		} `json:"config"`
	}](t, append(state, "config", "show")...)
	if revision == "" || shown.Revision != revision || shown.Config.Projects["sandbox"].Root != d.repo {
		t.Fatalf("config apply revision = %q, config show = %+v", revision, shown)
	}
	requireCLIFailure(t, 4, "REVISION_CONFLICT", append(state, "config", "apply", manifest, "--expect", "none")...)

	for _, args := range [][]string{append(state, "doctor"), append(offline, "doctor", manifest)} {
		profile := cliJSON[map[string]string](t, args...)
		flags, hasFlags := profile["flags"]
		if profile["profile"] != "fake" || profile["adapter"] != "fake" || profile["version"] != "built-in" ||
			profile["access"] != "read_only" || profile["network"] != "false" || !hasFlags || flags != "" {
			t.Fatalf("doctor %q output = %v", args, profile)
		}
	}

	input := filepath.Join(d.repo, "request.json")
	writeCLIFixture(t, input, []byte(`{"issue":"Smoke test"}`))
	submit := append(state, "submit", "demo", "--project", "sandbox", "--input", input)
	task := cliJSON[client.Task](t, append(submit, "--key", "smoke")...)
	if task.ID == "" || task.Workflow != "demo" || task.Project != "sandbox" || task.Revision != revision ||
		decodeCLIJSON[map[string]string](t, string(task.Inputs))["issue"] != "Smoke test" {
		t.Fatalf("submit output = %+v", task)
	}
	t.Run("submit_stdin_retry", func(t *testing.T) {
		stdin, err := os.Open(input)
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		original := os.Stdin
		defer func() { os.Stdin = original }()
		os.Stdin = stdin
		retry := cliJSON[client.Task](t, append(state, "submit", "demo", "--project", "sandbox", "--input", "-", "--key", "smoke")...)
		if retry.ID != task.ID || !retry.Deduplicated {
			t.Fatalf("retry output = %+v, original ID = %s", retry, task.ID)
		}
	})
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	listed := cliJSON[[]client.Task](t, append(state, "list")...)
	if len(listed) != 1 || listed[0].ID != task.ID || listed[0].Status != client.TaskAwaitingApproval {
		t.Fatalf("list output = %+v", listed)
	}

	approvals := cliJSON[[]client.Approval](t, append(state, "approvals", "list")...)
	if len(approvals) != 1 || approvals[0].TaskID != task.ID || approvals[0].State != client.ApprovalPending ||
		approvals[0].ID == "" || approvals[0].Hash == "" {
		t.Fatalf("approvals list output = %+v", approvals)
	}
	approval := approvals[0]
	stdout, stderr = cliSuccess(t, append(state, "approvals", "show", approval.ID)...)
	detail := decodeCLIJSON[client.Approval](t, stdout)
	if detail.ID != approval.ID || detail.Hash != approval.Hash || detail.TaskID != task.ID ||
		detail.State != client.ApprovalPending || len(detail.Subject) == 0 {
		t.Fatalf("approvals show output = %+v", detail)
	}
	requireCLIHints(t, stderr,
		"approve: goworker --state-dir "+cli.ShellQuote(d.state)+" approve "+approval.ID+" --hash "+approval.Hash,
		"reject:  goworker --state-dir "+cli.ShellQuote(d.state)+" reject "+approval.ID+" --reason \"...\"")
	if !cliJSON[client.Acceptance](t, append(state, "approve", approval.ID, "--hash", approval.Hash)...).Accepted {
		t.Fatal("approve did not report acceptance")
	}

	stdout, stderr = cliSuccess(t, append(state, "watch", task.ID)...)
	requireCLIWatch(t, stdout, task.ID, client.TaskSucceeded)
	hubOut, _ := cliSuccess(t, append(state, "status")...)
	hubStatus := decodeCLIJSON[client.HubStatus](t, hubOut)
	if hubStatus.ActiveTasks == nil || len(hubStatus.ActiveTasks) != 0 || hubStatus.MaxSlots < 1 || hubStatus.ActiveTask != nil {
		t.Fatalf("hub status output = %s", hubOut)
	}
	statusOut, statusErr := cliSuccess(t, append(state, "status", task.ID)...)
	finished := decodeCLIJSON[client.Task](t, statusOut)
	if finished.ID != task.ID || finished.Status != client.TaskSucceeded || finished.Delivery == nil ||
		finished.Delivery.Branch != "goworker/"+task.ID || len(finished.Delivery.Commit) < 7 {
		t.Fatalf("status output = %+v", finished)
	}
	branch := "branch: " + finished.Delivery.Branch + " (commit " + finished.Delivery.Commit[:7] + ")"
	checkout := "checkout: git -C " + cli.ShellQuote(d.repo) + " switch " + finished.Delivery.Branch
	requireCLIHints(t, stderr, branch, checkout)
	requireCLIHints(t, statusErr, branch, checkout)
	data, err := exec.Command("git", "-C", d.repo, "show", finished.Delivery.Branch+":smoke-result.txt").CombinedOutput()
	if err != nil || string(data) != "Smoke test passed.\n" {
		t.Fatalf("delivered result = %q, %v", data, err)
	}
}

func requireCLIHints(t *testing.T, stderr string, hints ...string) {
	t.Helper()
	lines := strings.Split(stderr, "\n")
	for _, hint := range hints {
		if !slices.Contains(lines, hint) {
			t.Errorf("stderr = %q; missing line %q", stderr, hint)
		}
	}
}

func requireCLIWatch(t *testing.T, stdout, task string, want client.TaskStatus) {
	t.Helper()
	lines := bufio.NewScanner(strings.NewReader(stdout))
	var seq int64
	var kind string
	var message, usage bool
	for lines.Scan() {
		event := decodeCLIJSON[client.Event](t, lines.Text())
		if event.TaskID == nil || *event.TaskID != task || event.Seq <= seq {
			t.Fatalf("unexpected event following sequence %d: %+v", seq, event)
		}
		seq, kind = event.Seq, event.Kind
		message = message || kind == "agent_message" && bytes.Contains(event.Data, []byte("fake: ok"))
		usage = usage || kind == "agent_usage"
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if kind != string(want) || (want == client.TaskSucceeded && (!message || !usage)) {
		t.Fatalf("watch did not report %s with the expected events:\n%s", want, stdout)
	}
}

func TestCLIErrorExitCodes(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	t.Run("internal", func(t *testing.T) {
		requireCLIFailure(t, 1, "already owned by a daemon", append(state, "serve")...)
	})
	t.Run("missing", func(t *testing.T) {
		requireCLIFailure(t, 3, "NOT_FOUND", append(state, "status", "t_9999")...)
	})
	t.Run("unavailable", func(t *testing.T) {
		d.stop()
		requireCLIFailure(t, 5, "daemon request failed", append(state, "submit", "demo", "--project", "sandbox")...)
	})
}

func TestCLIReservedPolicyExitCode(t *testing.T) {
	// The daemon does not currently send HTTP 403.
	if got := cli.ExitStatus(&client.APIError{StatusCode: http.StatusForbidden}); got != 6 {
		t.Fatalf("exit status for HTTP 403 = %d, want 6", got)
	}
}

func TestCLIWatchErrorExits(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	rejected := d.submit(t, "reject", "Review this request")
	d.awaitTask(t, rejected.ID, client.TaskAwaitingApproval)
	approval := d.pendingApproval(t, rejected.ID)
	cancelled := d.submit(t, "cancel", "Keep this queued until cancelled")
	if !cliJSON[client.Acceptance](t, append(state, "cancel", cancelled.ID)...).Accepted {
		t.Fatal("cancel did not report acceptance")
	}
	if !cliJSON[client.Acceptance](t, append(state, "reject", approval.ID, "--reason", "Needs changes")...).Accepted {
		t.Fatal("reject did not report acceptance")
	}

	for _, tt := range []struct {
		status client.TaskStatus
		id     string
		code   int
		hint   string
	}{
		{client.TaskFailed, rejected.ID, 10, "Needs changes"},
		{client.TaskCancelled, cancelled.ID, 11, ""},
	} {
		t.Run(string(tt.status), func(t *testing.T) {
			task := d.awaitTask(t, tt.id, tt.status)
			stdout, stderr := cliProcess(t, tt.code, append(state, "watch", task.ID)...)
			requireCLIWatch(t, stdout, task.ID, tt.status)
			if (tt.hint != "" && !strings.Contains(stderr, tt.hint)) || stderr != task.Reason+"\n" {
				t.Fatalf("watch stderr = %q, reason = %q, hint = %q", stderr, task.Reason, tt.hint)
			}
		})
	}

	t.Run("interrupted", func(t *testing.T) {
		task := d.submit(t, "interrupt", "Try to deliver to an existing branch")
		d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
		approval := d.pendingApproval(t, task.ID)
		if out, err := exec.Command("git", "-C", d.repo, "branch", "goworker/"+task.ID).CombinedOutput(); err != nil {
			t.Fatalf("create conflicting branch: %v: %s", err, out)
		}
		d.call(t, http.MethodPost, "/approvals/"+approval.ID, client.DecideApprovalRequest{
			Approve: true, Hash: approval.Hash,
		}, http.StatusOK, nil)
		task = d.awaitTask(t, task.ID, client.TaskInterrupted)
		stdout, stderr := cliProcess(t, 12, append(state, "watch", task.ID)...)
		requireCLIWatch(t, stdout, task.ID, client.TaskInterrupted)
		requireCLIHints(t, stderr, task.Reason)
		if !strings.Contains(stderr, "deliver: git update-ref") {
			t.Fatalf("watch did not explain interruption: %q", stderr)
		}

		if !cliJSON[client.ResumeResult](t, append(state, "resume", "--force")...).Resumed {
			t.Fatal("resume did not report success")
		}
		next := d.submit(t, "after-resume", "Show that dispatch resumed")
		d.awaitTask(t, next.ID, client.TaskAwaitingApproval)
	})
}
