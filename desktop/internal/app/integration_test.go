package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestDesktopFakeFlowAgainstDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := shortDir(t)
	binary := filepath.Join(dir, "goworker")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/goworker")
	build.Dir = "../../.."
	runSmokeCommand(t, build)

	project := filepath.Join(dir, "repo")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		runSmokeCommand(t, exec.CommandContext(ctx, "git", append([]string{"-C", project}, args...)...))
	}
	runGit("init", "-q")
	runGit("-c", "user.name=Smoke Test", "-c", "user.email=smoke@example.invalid", "commit", "--allow-empty", "-qm", "Initial commit")

	state := filepath.Join(dir, "state")
	goworkerCommand := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, binary, append([]string{"--state-dir", state}, args...)...)
	}
	runSmokeCommand(t, goworkerCommand("init", "--dir", project))
	manifestPath := filepath.Join(project, "goworker.yaml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	const check = `    check: {argv: ["/bin/sh", "-c", "if test -f fail-check; then echo 'Smoke test failed.'; exit 1; fi; echo 'Smoke test passed.' > smoke-result.txt"], timeout: 10m}`
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "    check: ") {
			lines[i] = check
		}
	}
	if err := os.WriteFile(manifestPath, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	daemonCmd := goworkerCommand("serve")
	log, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	daemonCmd.Stdout, daemonCmd.Stderr = log, log
	if err := daemonCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = daemonCmd.Process.Signal(os.Interrupt)
		_ = daemonCmd.Wait()
		if t.Failed() {
			raw, _ := os.ReadFile(log.Name())
			t.Logf("daemon output:\n%s", raw)
		}
	}()
	daemonClient := client.New(client.SocketPath(state))
	defer daemonClient.CloseIdleConnections()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, err = daemonClient.Hub(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	backend := NewClientBackend(daemonClient, daemon.Outage{})
	// A fresh daemon with no published config must still serve a clean empty snapshot.
	if emptySnap, err := backend.Snapshot(ctx); err != nil || emptySnap.Hub.Revision != nil || len(emptySnap.Workflows) != 0 {
		t.Fatalf("fresh unconfigured snapshot = %+v, %v", emptySnap, err)
	}
	if emptyCfg, err := backend.config(ctx); err != nil || len(emptyCfg.Workflows) != 0 {
		t.Fatalf("fresh unconfigured catalog = %+v, %v", emptyCfg, err)
	}

	runSmokeCommand(t, goworkerCommand("config", "apply", manifestPath, "--expect", "current"))
	feedCtx, stopFeed := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		backend.feed.run(feedCtx)
	}()
	defer func() { stopFeed(); <-done }()
	var copied string
	handler := NewAssetHandler(http.NotFoundHandler(), backend, func(command string) bool {
		copied = command
		return true
	}, nil)
	call := func(method, path, body string, response any) {
		t.Helper()
		request := httptest.NewRequestWithContext(ctx, method, path, bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d: %s", method, path, w.Code, w.Body.String())
		}
		if response != nil {
			if err := json.Unmarshal(w.Body.Bytes(), response); err != nil {
				t.Fatal(err)
			}
		}
	}

	var snap snapshot
	call("GET", "/snapshot.json", "", &snap)
	form := snap.Workflows["fix-issue"]
	if len(form.Projects) != 1 || form.Projects[0] != "repo" || !form.Inputs["issue"].Required {
		t.Fatalf("fake form: %+v", form)
	}

	var submitted, repeated task
	const body = `{"workflow":"fix-issue","project":"repo","inputs":{"issue":"Smoke test."},"key":"smoke-1"}`
	call("POST", "/tasks", body, &submitted)
	call("POST", "/tasks", body, &repeated)
	if repeated.ID != submitted.ID || !repeated.Deduplicated {
		t.Fatalf("idempotency: submitted %+v, repeated %+v", submitted, repeated)
	}

	var cursor int64
	watch := func(id, outcome string) map[string]bool {
		t.Helper()
		seen := make(map[string]bool)
		for !seen[outcome] {
			var page client.EventsPage
			call("GET", "/api/feed?after="+strconv.FormatInt(cursor, 10), "", &page)
			if ctx.Err() != nil {
				t.Fatalf("task %s did not reach %s, saw %v", id, outcome, seen)
			}
			for _, event := range page.Events {
				if event.Seq <= cursor {
					t.Fatalf("feed repeated cursor %d: %+v", cursor, event)
				}
				cursor = event.Seq
				if event.TaskID != nil && *event.TaskID == id {
					seen[event.Kind] = true
				}
			}
		}
		return seen
	}
	if seen := watch(submitted.ID, "awaiting_approval"); !seen["agent_message"] || !seen["agent_usage"] {
		t.Fatalf("missing transcript events: %v", seen)
	}
	call("GET", "/snapshot.json", "", &snap)
	if len(snap.Approvals) != 1 || len(snap.Hub.ActiveTasks) != 0 {
		t.Fatalf("awaiting approval: %+v", snap)
	}
	pending := snap.Approvals[0]
	route := "/approvals/" + url.PathEscape(pending.ID)
	var detail approvalDetail
	call("GET", route, "", &detail)
	if len(detail.Files) != 1 || detail.Files[0].Path != "smoke-result.txt" ||
		!strings.Contains(detail.Files[0].Patch, "+Smoke test passed.") ||
		len(detail.Checks) != 1 || detail.Checks[0].Status != checkPassed ||
		!strings.Contains(detail.Summary, "fake: ok") || len(detail.Usage) == 0 {
		t.Fatalf("approval review: %+v", detail)
	}
	call("POST", route, fmt.Sprintf(`{"approve":true,"hash":%q}`, pending.Hash), nil)
	if seen := watch(submitted.ID, "succeeded"); !seen["approval_approved"] {
		t.Fatalf("approval event missing: %v", seen)
	}
	call("GET", "/snapshot.json", "", &snap)
	if snap.Tasks[0].Delivery == nil {
		t.Fatalf("delivery missing: %+v", snap.Tasks[0])
	}
	var detailTask task
	call("GET", "/tasks/"+submitted.ID, "", &detailTask)
	if len(detailTask.Steps) != 1 || detailTask.Steps[0].Profile != "fake" || detailTask.Steps[0].TokensIn == nil {
		t.Fatalf("task detail steps: %+v", detailTask.Steps)
	}
	branch := snap.Tasks[0].Delivery.Branch
	call("POST", "/tasks/"+submitted.ID+"/copy-checkout", "", nil)
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if copied != "git -C "+shellQuote(canonicalProject)+" switch "+shellQuote(branch) {
		t.Fatalf("copied command = %q", copied)
	}
	runGit("show", branch+":smoke-result.txt")

	if err := os.WriteFile(filepath.Join(project, "fail-check"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "fail-check")
	runGit("-c", "user.name=Smoke Test", "-c", "user.email=smoke@example.invalid", "commit", "-qm", "Enable check failure")
	var failing task
	call("POST", "/tasks", strings.Replace(body, "smoke-1", "smoke-2", 1), &failing)
	watch(failing.ID, "failed")
	var failed checkResult
	call("GET", "/tasks/"+failing.ID+"/check", "", &failed)
	if failed.Status != checkFailed || failed.Unavailable || !strings.Contains(failed.Output, "Smoke test failed.") {
		t.Fatalf("failing check: %+v", failed)
	}
}

func runSmokeCommand(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd.Args, err, output)
	}
}
