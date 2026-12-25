package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const testHash = "0123456789abcdef0123456789abcdef"

// decisionDaemon serves one pending approval ap_0001 for task t_0001 and
// records the decisions posted to it.
type decisionDaemon struct {
	mu        sync.Mutex
	decisions []map[string]any
}

func (d *decisionDaemon) last(t *testing.T) map[string]any {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.decisions) != 1 {
		t.Fatalf("decisions = %v, want exactly one", d.decisions)
	}
	return d.decisions[0]
}

func startDecisionDaemon(t *testing.T, inbox client.Inbox) (*client.Client, *decisionDaemon) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	daemon := &decisionDaemon{}
	approval := client.Approval{ID: "ap_0001", TaskID: "t_0001", Step: 2, Hash: testHash, State: client.ApprovalPending,
		Subject: json.RawMessage(`{"evidence":[{"step":"implement"}]}`)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(client.ApprovalList{Approvals: []client.Approval{approval}})
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != approval.ID {
			http.Error(w, `{"error":{"code":"NOT_FOUND","message":"no"}}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(approval)
	})
	mux.HandleFunc("POST /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		body["id"] = r.PathValue("id")
		daemon.mu.Lock()
		daemon.decisions = append(daemon.decisions, body)
		daemon.mu.Unlock()
		_ = json.NewEncoder(w).Encode(client.Acceptance{Accepted: true})
	})
	mux.HandleFunc("GET /inbox", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(inbox) })
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return client.New(socket), daemon
}

// exitCode is 0 for a nil error and the process exit status otherwise.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	return ExitStatus(err)
}

// stubPrompt replaces the prompt seams until the test ends.
func stubPrompt(t *testing.T, tty bool, in string, out io.Writer) {
	t.Helper()
	oldTTY, oldIn, oldOut := promptIsTTY, promptIn, promptOut
	t.Cleanup(func() { promptIsTTY, promptIn, promptOut = oldTTY, oldIn, oldOut })
	promptIsTTY = func() bool { return tty }
	promptIn, promptOut = strings.NewReader(in), out
}

func TestDecideByTaskOrApproval(t *testing.T) {
	for _, tt := range []struct {
		name     string
		args     []string
		wantExit int
		want     map[string]any // subset of the posted decision; nil means none is posted
	}{
		{"approve by task with full hash", []string{"approve", "t_0001", "--hash", testHash}, 0, map[string]any{"id": "ap_0001", "decision": "approve", "hash": testHash}},
		{"approve by approval with prefix", []string{"approve", "ap_0001", "--hash", testHash[:12]}, 0, map[string]any{"id": "ap_0001", "decision": "approve", "hash": testHash}},
		{"approve with a prefix that is too short", []string{"approve", "t_0001", "--hash", testHash[:11]}, 2, nil},
		{"approve with a stale hash", []string{"approve", "t_0001", "--hash", "ffffffffffffffff"}, 4, nil},
		{"approve without hash and without a terminal", []string{"approve", "t_0001"}, 2, nil},
		{"approve a task without an approval", []string{"approve", "t_0002", "--hash", testHash}, 3, nil},
		{"reject by task", []string{"reject", "t_0001", "--reason", "no"}, 0, map[string]any{"id": "ap_0001", "decision": "reject", "hash": testHash, "reason": "no"}},
		{"reject needs a reason", []string{"reject", "t_0001"}, 2, nil},
		{"reject with a stale hash", []string{"reject", "t_0001", "--reason", "no", "--hash", "ffffffffffffffff"}, 4, nil},
		{"request changes by task", []string{"request-changes", "t_0001", "--feedback", "rename it"}, 0, map[string]any{"id": "ap_0001", "decision": "request_changes", "hash": testHash, "feedback": "rename it"}},
		{"request changes by approval", []string{"request-changes", "ap_0001", "--feedback", "rename it"}, 0, map[string]any{"id": "ap_0001", "decision": "request_changes", "hash": testHash}},
		{"request changes with a stale hash", []string{"request-changes", "t_0001", "--hash", "ffffffffffffffff", "--feedback", "x"}, 4, nil},
		{"request changes with a hash prefix", []string{"request-changes", "t_0001", "--hash", testHash[:12], "--feedback", "x"}, 0, map[string]any{"hash": testHash}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, daemon := startDecisionDaemon(t, client.Inbox{})
			stubPrompt(t, false, "", io.Discard)
			var err error
			captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") })
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if tt.want == nil {
				if len(daemon.decisions) != 0 {
					t.Fatalf("decisions = %v, want none", daemon.decisions)
				}
				return
			}
			got := daemon.last(t)
			for key, want := range tt.want {
				if got[key] != want {
					t.Errorf("%s = %v, want %v (decision %v)", key, got[key], want, got)
				}
			}
		})
	}
}

func TestApproveWithoutHashAsksOnATerminal(t *testing.T) {
	for _, tt := range []struct {
		answer   string
		wantExit int
	}{{"y\n", 0}, {"yes\n", 0}, {"n\n", 1}, {"\n", 1}} {
		t.Run(strings.TrimSpace(tt.answer), func(t *testing.T) {
			c, daemon := startDecisionDaemon(t, client.Inbox{})
			var prompt strings.Builder
			stubPrompt(t, true, tt.answer, &prompt)
			var err error
			captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, []string{"approve", "t_0001"}, "") })
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if !strings.Contains(prompt.String(), "implement") || !strings.Contains(prompt.String(), testHash[:12]) {
				t.Errorf("prompt = %q, want the evidence step and the hash prefix", prompt.String())
			}
			if tt.wantExit == 0 && daemon.last(t)["hash"] != testHash {
				t.Errorf("approved hash = %v", daemon.last(t)["hash"])
			}
		})
	}
}

func TestInboxAndNextPrint(t *testing.T) {
	inbox := client.Inbox{Items: []client.InboxItem{
		{Kind: client.InboxApproval, TaskID: "t_0001", Workflow: "demo", Step: 2, Member: "dev", Summary: "add login",
			NextActions: []string{"goworker approve t_0001", "goworker reject t_0001 --reason \"...\""}},
		{Kind: client.InboxFailure, TaskID: "t_0002", Workflow: "demo", Reason: "boom", NextActions: []string{"goworker resubmit t_0002"}},
	}}
	c, _ := startDecisionDaemon(t, inbox)
	for _, tt := range []struct {
		name string
		args []string
		want []string
		not  []string
	}{
		{"inbox text", []string{"inbox"}, []string{"approval  t_0001  demo  after step 2 by dev  add login", "  goworker --state-dir /s approve t_0001", "failure  t_0002", "(boom)"}, nil},
		{"next text", []string{"next"}, []string{"t_0001", "approve t_0001"}, []string{"t_0002"}},
		{"inbox json", []string{"inbox", "--json"}, []string{`"items"`, `"t_0002"`}, nil},
		{"next json", []string{"next", "--json"}, []string{`"task_id":"t_0001"`}, []string{"t_0002", `"items"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "--state-dir /s ") })
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("output %q missing %q", out, want)
				}
			}
			for _, not := range tt.not {
				if strings.Contains(out, not) {
					t.Errorf("output %q contains %q", out, not)
				}
			}
		})
	}
}

func TestEmptyInbox(t *testing.T) {
	c, _ := startDecisionDaemon(t, client.Inbox{Items: []client.InboxItem{}})
	for args, want := range map[string]string{"inbox": "Nothing needs you.\n", "next": "Nothing needs you.\n", "next --json": "null\n", "inbox --json": "{\"items\":[]}\n"} {
		out := captureStdout(t, func() {
			if err := Run(t.Context(), Deps{}, c, strings.Fields(args), ""); err != nil {
				t.Fatal(err)
			}
		})
		if out != want {
			t.Errorf("%s = %q, want %q", args, out, want)
		}
	}
	if err := Run(t.Context(), Deps{}, c, []string{"inbox", "extra"}, ""); ExitStatus(err) != 2 {
		t.Errorf("extra argument = %v, want usage error", err)
	}
}

// Finished work comes after what stops something, and next shows one thing only.
func TestInboxListsFinishedWork(t *testing.T) {
	ready := []client.InboxItem{
		{Kind: client.InboxReady, TaskID: "t_0004", Workflow: "demo", Summary: "dark theme", Into: "main", NextActions: []string{"goworker deliver t_0004"}},
		{Kind: client.InboxReady, TaskID: "t_0003", Workflow: "demo", NextActions: []string{"goworker deliver t_0003"}},
	}
	failure := client.InboxItem{Kind: client.InboxFailure, TaskID: "t_0002", Workflow: "demo", NextActions: []string{"goworker resubmit t_0002"}}
	first := "Finished work, ready to deliver:\nready  t_0004  demo  into main  dark theme\n  goworker deliver t_0004\n"
	second := "ready  t_0003  demo\n  goworker deliver t_0003\n"
	quiet, _ := startDecisionDaemon(t, client.Inbox{Items: []client.InboxItem{}, Ready: ready})
	busy, _ := startDecisionDaemon(t, client.Inbox{Items: []client.InboxItem{failure}, Ready: ready})
	for _, tt := range []struct {
		name string
		c    *client.Client
		args string
		want string
	}{
		{"inbox", quiet, "inbox", "Nothing needs you.\n" + first + second},
		{"next", quiet, "next", "Nothing needs you.\n" + first},
		{"inbox after a failure", busy, "inbox", "failure  t_0002  demo\n  goworker resubmit t_0002\n" + first + second},
		{"next with a failure", busy, "next", "failure  t_0002  demo\n  goworker resubmit t_0002\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := captureStdout(t, func() {
				if err := Run(t.Context(), Deps{}, tt.c, strings.Fields(tt.args), ""); err != nil {
					t.Fatal(err)
				}
			})
			if out != tt.want {
				t.Errorf("%s = %q, want %q", tt.args, out, tt.want)
			}
		})
	}
	out := captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, quiet, []string{"next", "--json"}, ""); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, `"task_id":"t_0004"`) {
		t.Errorf("next --json = %q", out)
	}
}

func TestPausedInboxItemSaysWhatResumesIt(t *testing.T) {
	resumeAt := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	for _, tt := range []struct {
		name   string
		reason string
		want   string
	}{
		{"configuration changed", client.PauseConfigChanged, "repin to continue with the current configuration"},
		{"decision", client.PauseDecisionNeeded, "a value is missing; choose a path"},
		{"login required", client.PauseLoginRequired, "log in to the provider, then resume"},
		{"provider limit", client.PauseProviderLimit, "resumes 2026-12-22 10:00"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			item := client.InboxItem{Kind: client.InboxPaused, TaskID: "t_1", Reason: tt.reason}
			if tt.reason == client.PauseProviderLimit {
				item.ResumeAt = &resumeAt
			}
			var out strings.Builder
			printInboxItem(&out, item, "")
			if !strings.Contains(out.String(), tt.want) {
				t.Fatalf("line = %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func TestApprovalInboxItemShowsTheReviewerVerdict(t *testing.T) {
	for _, tt := range []struct {
		name     string
		item     client.InboxItem
		want     []string
		wantNone string
	}{
		{"changes with findings", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Verdict: "changes", Findings: "Add a test.\nRename x."},
			[]string{"  reviewer verdict: changes\n", "  findings:\n    Add a test.\n    Rename x.\n"}, ""},
		{"approve without findings", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Verdict: "approve"},
			[]string{"  reviewer verdict: approve\n"}, "findings"},
		{"no review", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1"}, nil, "reviewer"},
		{"risk reasons", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Risk: &client.ApprovalRisk{
			Policy: "by_risk", Outcome: "human", Reasons: []string{"require paths.require_approval: go.mod matches go.mod"}}},
			[]string{"  why a person decides:\n    require paths.require_approval: go.mod matches go.mod\n"}, "--reason"},
		{"blocked change", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Risk: &client.ApprovalRisk{
			Blocked: true, Reasons: []string{"block secrets: private key in a.go"}}},
			[]string{"block secrets: private key in a.go", "approving it needs --reason"}, ""},
		{"delivery conflicts", client.InboxItem{Kind: client.InboxDelivery, TaskID: "t_1", Reason: "the merge into develop has conflicts", Conflicts: []string{"a.go", "b.go"}},
			[]string{"delivery  t_1", "(the merge into develop has conflicts)\n  conflicts:\n    a.go\n    b.go\n  to resolve them, merge the branch of the task"}, "reviewer"},
		{"held project", client.InboxItem{Kind: client.InboxFailure, TaskID: "t_1", Status: client.TaskInterrupted, Holds: "repo",
			NextActions: []string{"goworker recover retry t_1"}},
			[]string{"  project repo is held: its queued tasks wait until this task is recovered\n", "  goworker recover retry t_1\n"}, ""},
		{"control characters are escaped", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Verdict: "changes\x1b[2J"},
			[]string{"reviewer verdict: changes"}, "\x1b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			printInboxItem(&out, tt.item, "")
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want %q", out.String(), want)
				}
			}
			if tt.wantNone != "" && strings.Contains(out.String(), tt.wantNone) {
				t.Errorf("output = %q, want no %q", out.String(), tt.wantNone)
			}
		})
	}
}

func TestPrintInboxItemExact(t *testing.T) {
	t.Parallel()
	resumeAt := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	tests := []struct {
		name    string
		item    client.InboxItem
		globals string
		want    string
	}{
		{"autonomy paused names neither task nor workflow",
			client.InboxItem{Kind: client.InboxAutonomyPaused, TaskID: "t_1", Workflow: "dev", Reason: "deploy freeze", NextActions: []string{"goworker autonomy resume"}},
			"--state-dir /s ", "autonomy_paused  (deploy freeze)\n  goworker --state-dir /s autonomy resume\n"},
		{"trigger names itself and no task",
			client.InboxItem{Kind: client.InboxTrigger, TriggerID: "mail", Workflow: "dev", Reason: "no network", NextActions: []string{"goworker triggers log mail"}},
			"", "trigger  mail  dev  (no network)\n  goworker triggers log mail\n"},
		{"budget with the time it resumes", client.InboxItem{Kind: client.InboxBudget, TaskID: "t_1", Workflow: "dev", ResumeAt: &resumeAt, Reason: client.PauseBudget},
			"", "budget  t_1  dev  resumes 2026-12-22 10:00  (budget)\n"},
		{"budget without a time", client.InboxItem{Kind: client.InboxBudget, TaskID: "t_1", Workflow: "dev"}, "", "budget  t_1  dev\n"},
		{"approval by a member", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Workflow: "dev", Step: 2, Member: "coder", Summary: "add x",
			NextActions: []string{"goworker approve t_1", "goworker reject t_1"}},
			"", "approval  t_1  dev  after step 2 by coder  add x\n  goworker approve t_1\n  goworker reject t_1\n"},
		{"approval without a member", client.InboxItem{Kind: client.InboxApproval, TaskID: "t_1", Workflow: "dev", Step: 1}, "", "approval  t_1  dev  after step 1\n"},
		{"paused for a provider limit", client.InboxItem{Kind: client.InboxPaused, TaskID: "t_1", Workflow: "dev", Reason: client.PauseProviderLimit, ResumeAt: &resumeAt},
			"", "paused  t_1  dev  resumes 2026-12-22 10:00  (provider_limit)\n"},
		{"paused with nothing to wait for", client.InboxItem{Kind: client.InboxPaused, TaskID: "t_1", Workflow: "dev"}, "", "paused  t_1  dev\n"},
		{"failure with a held project", client.InboxItem{Kind: client.InboxFailure, TaskID: "t_1", Workflow: "dev", Summary: "broke", Reason: "check failed", Holds: "repo",
			NextActions: []string{"goworker recover show t_1"}},
			"--state-dir /s ", "failure  t_1  dev  broke  (check failed)\n  project repo is held: its queued tasks wait until this task is recovered\n  goworker --state-dir /s recover show t_1\n"},
		{"only the first line of a long failure", client.InboxItem{Kind: client.InboxFailure, TaskID: "t_1", Workflow: "dev", Reason: "check\x1b[2J failed\nLines that report a failure:\n--- FAIL"},
			"", "failure  t_1  dev  (check\\x1b[2J failed)\n"},
		{"the globals go in after the first goworker only", client.InboxItem{Kind: client.InboxCoordinator, TaskID: "t_1", Workflow: "dev",
			NextActions: []string{"goworker wake t_1 --note \"goworker x\""}},
			"-g ", "coordinator  t_1  dev\n  goworker -g wake t_1 --note \"goworker x\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			printInboxItem(&out, tt.item, tt.globals)
			if out.String() != tt.want {
				t.Errorf("printInboxItem = %q, want %q", out.String(), tt.want)
			}
		})
	}
}
