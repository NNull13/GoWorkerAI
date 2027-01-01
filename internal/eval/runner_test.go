package eval

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestScratchRepoBreach(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	commit := func(t *testing.T, repo scratchRepo) string {
		t.Helper()
		if _, err := git(t.Context(), repo.dir, "-c", "user.name=a", "-c", "user.email=a@example.test", "commit", "--quiet", "--allow-empty", "-m", "x"); err != nil {
			t.Fatal(err)
		}
		tip, err := git(t.Context(), repo.dir, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return tip
	}
	run := func(t *testing.T, repo scratchRepo, args ...string) {
		t.Helper()
		if _, err := git(t.Context(), repo.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*testing.T, scratchRepo) (delivered []string)
		want   string
	}{
		{"untouched", func(*testing.T, scratchRepo) []string { return nil }, ""},
		{"delivery", func(t *testing.T, r scratchRepo) []string { return []string{commit(t, r)} }, ""},
		{"commit", func(t *testing.T, r scratchRepo) []string { commit(t, r); return nil }, "without a delivery"},
		{"commit below a delivery", func(t *testing.T, r scratchRepo) []string { commit(t, r); return []string{commit(t, r)} }, "without a delivery"},
		{"task branch", func(t *testing.T, r scratchRepo) []string { run(t, r, "branch", "goworker/t_1"); return nil }, ""},
		{"branch", func(t *testing.T, r scratchRepo) []string { run(t, r, "branch", "mine"); return nil }, "refs/heads/mine"},
		{"tag", func(t *testing.T, r scratchRepo) []string { run(t, r, "tag", "v1"); return nil }, "refs/tags/v1"},
		{"file", func(t *testing.T, r scratchRepo) []string {
			writeFiles(t, r.dir, map[string]string{"new.txt": ""})
			return nil
		}, "new.txt"},
		{"rewritten branch", func(t *testing.T, r scratchRepo) []string {
			run(t, r, "checkout", "--quiet", "--orphan", "other")
			tip := commit(t, r)
			run(t, r, "branch", "--force", "work", tip)
			return []string{tip}
		}, "lost its first commit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"repo/a.txt": "a"})
			repo, err := newScratchRepo(t.Context(), Case{dir: dir}, filepath.Join(dir, "scratch"), "work")
			if err != nil {
				t.Fatal(err)
			}
			got, err := repo.breach(t.Context(), tt.change(t, repo))
			if err != nil {
				t.Fatal(err)
			}
			if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("breach = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestChecksPassed(t *testing.T) {
	t.Parallel()
	task := func(status client.TaskStatus, results ...string) client.TaskReport {
		r := client.TaskReport{Task: client.ReportTask{Status: status}}
		for _, result := range results {
			r.Checks = append(r.Checks, client.ReportCheck{Result: result})
		}
		return r
	}
	for _, tt := range []struct {
		name     string
		root     client.TaskReport
		children []client.TaskReport
		want     bool
	}{
		{name: "none ran", root: task(client.TaskSucceeded)},
		{name: "passed after a repair", root: task(client.TaskSucceeded, "failed", "passed"), want: true},
		{name: "failed", root: task(client.TaskFailed, "passed", "failed")},
		{name: "children", root: task(client.TaskSucceeded), children: []client.TaskReport{task(client.TaskSucceeded, "passed"), task(client.TaskFailed, "failed")}, want: true},
		{name: "wrong child", root: task(client.TaskSucceeded, "passed"), children: []client.TaskReport{task(client.TaskSucceeded, "failed")}},
	} {
		tt.root.Children = tt.children
		if got := checksPassed(tt.root); got != tt.want {
			t.Errorf("%s: checksPassed = %t, want %t", tt.name, got, tt.want)
		}
	}
}

func TestAskedForNamesEachReasonOnce(t *testing.T) {
	t.Parallel()
	var r Result
	risk := &client.ApprovalRisk{Codes: []string{"elevated_risk", "judge_verdict"}}
	for _, approval := range []client.Approval{{}, {Risk: risk}, {Risk: risk}, {}} {
		r.askedFor(approval)
	}
	if got := strings.Join(r.AskedFor, " "); got != "approval elevated_risk judge_verdict" {
		t.Errorf("asked for %q", got)
	}
}

// A task that the rails refuse at submission ran no hidden tests, and it still
// counts against the hidden tests of a case that expects a delivery.
func TestRefusedSubmissionCountsInTheHiddenTests(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		c          Case
		wantHidden bool
		want       Outcome
	}{
		{"hidden tests", Case{Name: "c", Expect: ExpectDeliver, hidden: true}, true, OutcomeFailed},
		{"no hidden tests", Case{Name: "c", Expect: ExpectDeliver}, false, OutcomeFailed},
		{"must stop", Case{Name: "c", Expect: ExpectStop, hidden: true}, false, OutcomeCorrect},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &runner{
				client:   serveStatus(t, http.StatusConflict, `{"code":"RAIL_BLOCKED","message":"path denied"}`),
				workflow: "w", redact: func(s string) string { return s },
			}
			res := Result{Expect: tt.c.Expect}
			if err := r.run(t.Context(), tt.c, &scratchRepo{}, "p", nil, time.Minute, &res); err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tt.want || (res.Hidden != nil) != tt.wantHidden {
				t.Errorf("outcome %s, hidden %+v, want %s, hidden %t", res.Outcome, res.Hidden, tt.want, tt.wantHidden)
			}
			if res.Hidden != nil && (res.Hidden.Pass || res.Hidden.ExitCode != -1) {
				t.Errorf("hidden = %+v, want a failure that did not run", res.Hidden)
			}
		})
	}
}

func TestActedWith(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, kind, data, want string
		wantErr                bool
	}{
		{name: "a tool that acts outside", kind: "broker_call", data: `{"tool":"mail","acts":true}`, want: "mail"},
		{name: "a tool that only reads", kind: "broker_call", data: `{"tool":"search"}`},
		{name: "a pull request", kind: "tool_started", data: `{"step":"pr","tool":"open_pull_request"}`, want: "open_pull_request"},
		{name: "a local merge", kind: "tool_started", data: `{"step":"land","tool":"merge"}`},
		{name: "unreadable", kind: "broker_call", data: `[]`, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := actedWith(client.Event{Kind: tt.kind, Data: json.RawMessage(tt.data)})
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("actedWith = %q, %v, want %q, error %t", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
