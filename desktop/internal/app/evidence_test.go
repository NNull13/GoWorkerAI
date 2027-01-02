package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestParseDiffSplitsFilesAndKeepsRawPatch(t *testing.T) {
	patches := []string{
		"diff --git a/dir b/file.txt b/dir b/file.txt\nold mode 100644\nnew mode 100755\n",
		"diff --git a/old.txt b/old.txt\n--- a/old.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-removed\n",
		"diff --git a/before.txt b/after.txt\nsimilarity index 100%\nrename from before.txt\nrename to after.txt\n",
		"diff --git \"a/caf\\303\\251.txt\" \"b/caf\\303\\251.txt\"\n--- /dev/null\n+++ \"b/caf\\303\\251.txt\"\n@@ -0,0 +1 @@\n+<script>bad</script>\n",
		"diff --git a/bin.dat b/bin.dat\nGIT binary patch\nliteral 5\nMcmZQzWctql00IpG0{{R3\n",
	}
	names := []string{"dir b/file.txt", "old.txt", "after.txt", "café.txt", "bin.dat"}
	files := parseDiff(strings.Join(patches, ""))
	if len(files) != len(names) {
		t.Fatalf("files = %+v", files)
	}
	for i, f := range files {
		if f.Path != names[i] || f.Patch != patches[i] {
			t.Errorf("file %d = %+v", i, f)
		}
	}
	if files := parseDiff(""); len(files) != 0 {
		t.Fatalf("empty diff = %+v", files)
	}
}

func TestApprovalReadsTheReviewedDiffFromTheDaemon(t *testing.T) {
	t.Parallel()
	const patch = "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+caf\xe9\n"
	tests := []struct {
		name            string
		subject         string
		events          []client.Event
		wantFiles       int
		wantUnavailable bool
		wantRequest     string
	}{
		{"reviewed diff", `{"snapshot":"ab12","evidence":[{"step":"implement","snapshot":"older"}]}`, nil, 1, false, "GET /tasks/t_2/diff?snapshot=ab12"},
		{"pruned diff", `{"snapshot":"gone"}`, []client.Event{{Kind: "step_completed", Data: json.RawMessage(`{"report":"artifacts/t_2/implement.diff"}`)}}, 0, true, "GET /tasks/t_2/diff?snapshot=gone"},
		{"pruned repair", `{"snapshot":"gone"}`, []client.Event{{Kind: "fix_attempt_completed", Data: json.RawMessage(`{"report":"artifacts/t_2/fix.diff"}`)}}, 0, true, "GET /tasks/t_2/diff?snapshot=gone"},
		{"only actions", `{"snapshot":"gone"}`, []client.Event{{Kind: "awaiting_approval", Data: json.RawMessage(`{}`)}}, 0, false, "GET /tasks/t_2/diff?snapshot=gone"},
		{"no snapshot", `{}`, nil, 0, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var requests []string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, client.Approval{ID: "ap_1", TaskID: "t_2", Subject: json.RawMessage(tt.subject)})
			})
			mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
				reply(w, http.StatusOK, client.Task{ID: r.PathValue("id"), Inputs: json.RawMessage(`{}`)})
			})
			mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, client.EventList{Events: tt.events})
			})
			mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
				reply(w, http.StatusOK, client.Revision{ID: "rev1", Data: []byte(`{}`)})
			})
			mux.HandleFunc("GET /tasks/{id}/diff", func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.RequestURI())
				if r.URL.Query().Get("snapshot") != "ab12" {
					reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "the diff was pruned"})
					return
				}
				reply(w, http.StatusOK, client.TaskDiff{Step: "implement", Snapshot: "ab12", Patch: []byte(patch)})
			})
			got, err := newBackendOver(t, mux).Approval(t.Context(), "ap_1")
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Files) != tt.wantFiles || got.DiffUnavailable != tt.wantUnavailable {
				t.Fatalf("files = %+v, unavailable %v", got.Files, got.DiffUnavailable)
			}
			if tt.wantFiles == 1 && (got.Files[0].Path != "a.txt" || got.Files[0].Patch != patch) {
				t.Fatalf("file = %+v", got.Files[0])
			}
			if strings.Join(requests, "\n") != tt.wantRequest {
				t.Fatalf("requests = %q, want %q", requests, tt.wantRequest)
			}
		})
	}
}

func TestTaskWorkReadsTheLastStoredChange(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, client.EventList{Events: []client.Event{{Kind: "agent_message", Data: json.RawMessage(`{"step_id":"implement","text":"done"}`)}}})
	})
	mux.HandleFunc("GET /tasks/{id}/diff", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("id") == "t_pruned":
			reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "the diff was pruned"})
		case r.PathValue("id") == "t_broken":
			reply(w, http.StatusInternalServerError, client.ErrorResponse{Code: "INTERNAL", Message: "no disk"})
		default:
			reply(w, http.StatusOK, client.TaskDiff{Patch: []byte("diff --git a/a.txt b/a.txt\n+x\n")})
		}
	})
	b := newBackendOver(t, mux)
	for id, want := range map[string]workView{
		"t_1":      {Files: []diffFile{{Path: "a.txt", Patch: "diff --git a/a.txt b/a.txt\n+x\n"}}, Summary: "done"},
		"t_pruned": {DiffUnavailable: true, Summary: "done"},
	} {
		if got, err := b.TaskWork(t.Context(), id); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("work of %s = %+v, %v, want %+v", id, got, err, want)
		}
	}
	if _, err := b.TaskWork(t.Context(), "t_broken"); err == nil {
		t.Error("a failed read of the change looked like a task without changes")
	}
}

func TestTaskCheckReadsTheFailedLogFromTheDaemon(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		task        client.Task
		want        checkResult
		wantRequest string
	}{
		{
			name:        "repaired check",
			task:        client.Task{Status: client.TaskFailed, Reason: "check_failed: step test failed with exit status 1; see artifacts/t_1/.fix-2/test.log\nFAIL"},
			want:        checkResult{Step: "test", Status: checkFailed, Output: "FAIL\n", Truncated: true},
			wantRequest: "/tasks/t_1/logs?repair=2&round=1&step=test&tail=16384",
		},
		{
			name:        "pruned log",
			task:        client.Task{Status: client.TaskFailed, Reason: "step gone failed with exit status 2; see artifacts/t_1/gone.log"},
			want:        checkResult{Step: "gone", Status: checkFailed, Unavailable: true},
			wantRequest: "/tasks/t_1/logs?repair=0&round=1&step=gone&tail=16384",
		},
		{name: "another failure", task: client.Task{Status: client.TaskFailed, Reason: "timeout"}},
		{name: "not failed", task: client.Task{Status: client.TaskSucceeded}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var request string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
				task := tt.task
				task.ID, task.Inputs = r.PathValue("id"), json.RawMessage(`{}`)
				reply(w, http.StatusOK, task)
			})
			mux.HandleFunc("GET /tasks/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
				request = r.URL.RequestURI()
				if r.URL.Query().Get("step") == "gone" {
					reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "the log was pruned"})
					return
				}
				reply(w, http.StatusOK, client.TaskLogText{Text: "FAIL\n", Truncated: true})
			})
			got, err := newBackendOver(t, mux).TaskCheck(t.Context(), "t_1")
			if err != nil || got != tt.want {
				t.Fatalf("check = %+v, %v; want %+v", got, err, tt.want)
			}
			if request != tt.wantRequest {
				t.Fatalf("request = %q, want %q", request, tt.wantRequest)
			}
		})
	}
}

// newBackendOver returns a backend whose daemon answers with mux.
func newBackendOver(t *testing.T, mux *http.ServeMux) *ClientBackend {
	t.Helper()
	api := client.New(client.SocketPath(stubDaemon(t, mux)))
	t.Cleanup(api.CloseIdleConnections)
	return NewClientBackend(api, daemon.Outage{})
}

// The window shows the reviewer apart, so the summary is that of whoever did the work.
func TestWorkSummary(t *testing.T) {
	event := func(kind, data string) client.Event { return client.Event{Kind: kind, Data: json.RawMessage(data)} }
	events := []client.Event{
		event("agent_message", `{"step_id":"implement","text":"first try"}`),
		event("agent_message", `{"step_id":"implement","text":"done"}`),
		event("agent_message", `{"step_id":"review","text":"approve"}`),
		event("awaiting_approval", `{"approval_id":"ap_1"}`),
		event("agent_message", `{"step_id":"implement","text":"after the review"}`),
	}
	for _, tt := range []struct {
		name     string
		approval string
		steps    []string
		want     string
	}{
		{"work and review", "ap_1", []string{"implement", "check", "review"}, "done"},
		{"check first", "ap_1", []string{"check", "review"}, "approve"},
		{"no message", "ap_1", []string{"check"}, ""},
		{"whole task", "", nil, "after the review"},
	} {
		if got := workSummary(events, tt.approval, tt.steps); got != tt.want {
			t.Errorf("%s: summary = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestLogOutputDropsTheHeader(t *testing.T) {
	for text, want := range map[string]string{
		"adapter: command\nargv: [\"make\"]\n---\nFAIL\n---\nstatus: exit status 1": "FAIL\n---\nstatus: exit status 1",
		"adapter: command\ncut before the output":                                   "adapter: command\ncut before the output",
		"FAIL\n---\nmore": "FAIL\n---\nmore",
	} {
		if got := logOutput(text); got != want {
			t.Errorf("logOutput(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestFailedStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reason string
		step   string
		log    string // step, round and repair of the log
		wantOK bool
	}{
		{"step", "step test failed with exit status 1; see artifacts/t_1/test.log", "test", "test 1 0", true},
		{"check with output", "check_failed: step test failed with exit status 1; see artifacts/t_1/test.log\nFAIL e2e\n", "test", "test 1 0", true},
		{"later round", "step test failed with exit status 1; see artifacts/t_1/test.3.log", "test", "test 3 0", true},
		{"lint of a repair", "check_failed: step a.check failed with exit status 1; see artifacts/t_1/.fix-2/a.check.lint.log\nx", "a.check", "a.check.lint 1 2", true},
		{"dot with a low number", "step v1.0 failed with exit status 1; see artifacts/t_1/v1.0.log", "v1.0", "v1.0 1 0", true},
		{"unrelated reason", "cancelled by operator", "", "", false},
		{"no exit status", "step test failed with exit status x; see artifacts/t_1/test.log", "", "", false},
		{"no log", "step test failed with exit status 1", "", "", false},
		{"not a log", "step test failed with exit status 1; see artifacts/t_1/test.diff", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			step, log, ok := failedStep(tt.reason)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got := fmt.Sprintf("%s %d %d", log.Step, log.Round, *log.Repair); step != tt.step || got != tt.log || log.Tail != checkLogTail {
				t.Fatalf("failedStep = %q, %q (tail %d); want %q, %q", step, got, log.Tail, tt.step, tt.log)
			}
		})
	}
}

func TestPassedChecksCountsImplicitAndExplicitChecks(t *testing.T) {
	t.Parallel()
	var explicit workflowForm
	if err := json.Unmarshal([]byte(`{"steps":[{"id":"build","type":"agent"},{"id":"test","type":"check"},{"id":"gate","type":"approval"}]}`), &explicit); err != nil {
		t.Fatal(err)
	}
	event := func(kind string, step int, data string) client.Event {
		return client.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}
	}
	tests := []struct {
		name     string
		events   []client.Event
		workflow workflowForm
		want     []checkResult
	}{
		{
			name:   "check inside its agent step",
			events: []client.Event{event("check_passed", 1, `{"step":"implement.check"}`)},
			want:   []checkResult{{Step: "implement.check", Status: checkPassed}},
		},
		{
			name:     "separate check step completion",
			workflow: explicit,
			events:   []client.Event{event("step_completed", 1, `{"step":"test","output":"ok"}`)},
			want:     []checkResult{{Step: "test", Status: checkPassed, Output: "ok"}},
		},
		{
			name:   "one entry per check",
			events: []client.Event{event("check_passed", 1, `{"step":"a.check"}`), event("check_passed", 1, `{"step":"a.check"}`)},
			want:   []checkResult{{Step: "a.check", Status: checkPassed}},
		},
		{
			name:   "checks after the approval step and failures are left out",
			events: []client.Event{event("check_passed", 4, `{"step":"later.check"}`), event("check_failed", 1, `{"step":"a.check"}`)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := passedChecks(tt.events, tt.workflow, 3)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("passedChecks() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
