//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// The checks are what the program is for, so they must see each kind of loss.
func TestCheckRepository(t *testing.T) {
	const done, other = "p0-000001", "p0-000004"
	merge := func(job string) []string {
		return []string{"write " + job, "commit " + `Merge "endurance job ` + job + `"`}
	}
	for _, tt := range []struct {
		name  string
		steps []string
		want  string
	}{
		{"each job once", append(merge(done), merge(other)...), ""},
		{"lost", merge(done), "p0-000004 (t_2) arrived 0 times"},
		{"twice", append(append(merge(done), merge(other)...), merge(other)...), "p0-000004 (t_2) arrived 2 times"},
		{"commit of nobody", append(append(merge(done), merge(other)...), "commit odd"), "a commit of no job: odd"},
		{"file missing", append(append(merge(done), merge(other)...), "remove "+done), "the file of p0-000001 is not in the checkout"},
		{"branch of a replaced task", append(append(merge(done), merge(other)...), "branch goworker/t_0"), ""},
		{"branch of a delivered task", append(append(merge(done), merge(other)...), "branch goworker/t_1"), "keeps refs/heads/goworker/t_1"},
		{"branch of a joined part", append(append(merge(done), merge(other)...), "branch goworker/t_8"), "p0 keeps refs/heads/goworker/t_8"},
		{"lost part", append(append(merge(done), merge(other)...), "remove p0-000006-2"), "the file of p0-000006-2 is not in the checkout"},
		{"snapshot ref", append(append(merge(done), merge(other)...), "ref refs/goworker/parallel/a/1/2"), "keeps refs/goworker/parallel/a/1/2"},
		{"workspace ref", append(append(merge(done), merge(other)...), "ref refs/goworker/t_1-0"), "keeps refs/goworker/t_1-0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo, env := t.TempDir(), runEnv(t.TempDir(), t.TempDir())
			run := func(args ...string) {
				t.Helper()
				if _, err := git(t.Context(), env, repo, args...); err != nil {
					t.Fatal(err)
				}
			}
			commit := func(message string) {
				t.Helper()
				run("add", "--all")
				run("-c", "user.name=a", "-c", "user.email=a@example.test", "commit", "--quiet", "--allow-empty", "-m", message)
			}
			run("init", "--quiet", "--initial-branch="+branch)
			commit(firstCommit)
			parts := []string{"write p0-000006-1", "write p0-000006-2", `commit Merge "endurance job p0-000006"`}
			for _, step := range append(parts, tt.steps...) {
				verb, value, _ := strings.Cut(step, " ")
				path := filepath.Join(repo, jobFile(value))
				switch verb {
				case "write":
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "remove":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "commit":
					commit(value)
				case "branch":
					run("branch", value)
				case "ref":
					run("update-ref", value, "HEAD")
				}
			}
			r := &report{}
			o := &operator{report: r, jobs: []*job{
				{id: done, project: "p0", task: "t_1", past: []string{"t_0"}}, {id: other, project: "p0", task: "t_2"},
				{id: "p1-000002", project: "p1", task: "t_3"}, {id: "p0-000005", project: "p0", task: "t_4", workflow: sendsParts},
				{id: "p0-000006", project: "p0", task: "t_7", workflow: hasBranches, children: []string{"t_8", "t_9"}},
			}}
			if err := o.checkRepository(t.Context(), env, "p0", repo); err != nil {
				t.Fatal(err)
			}
			got := strings.Join(r.Findings, "\n")
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("findings = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckChildren(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		started map[string][]string
		want    string
	}{
		{"each one once", map[string][]string{"t_1": {"a", "b"}, "t_2": {"a", "b"}}, ""},
		{"earlier try", map[string][]string{"t_0": {"a"}, "t_1": {"a", "b"}, "t_2": {"a", "b"}}, ""},
		{"lost", map[string][]string{"t_1": {"a", "b"}, "t_2": {"b"}}, "task t_2 of p2-000002 started 1 tasks, want 2"},
		{"none", map[string][]string{"t_2": {"a", "b"}}, "task t_1 of p1-000001 started 0 tasks, want 2"},
		{"repeated", map[string][]string{"t_1": {"b", "a", "b"}, "t_2": {"a", "b"}}, `task t_1 started the same work twice: ["a" "b" "b"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := &operator{report: &report{}, jobs: []*job{
				{id: "p0-000000", workflow: "plain", task: "t_9"}, {id: "p1-000001", workflow: sendsParts, task: "t_1"}, {id: "p2-000002", workflow: hasBranches, task: "t_2"},
			}}
			o.checkChildren(tt.started)
			if got := strings.Join(o.report.Findings, "\n"); tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("findings = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckStateFindsLeftovers(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "workspaces", "t_1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "state.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &report{}
	if err := checkState(t.Context(), state, r); err != nil {
		t.Fatal(err)
	}
	if len(r.Findings) != 1 || !strings.Contains(r.Findings[0], "stay in workspaces, such as t_1") {
		t.Errorf("findings = %q", r.Findings)
	}
}

func TestStuckNamesTheJob(t *testing.T) {
	t.Parallel()
	o := &operator{jobs: []*job{{id: "a", done: true}, {id: "b", task: "t_9", status: client.TaskRunning}, {id: "c"}}}
	for _, j := range o.jobs[:2] {
		j.changed = j.changed.AddDate(2000, 0, 0)
	}
	if got := o.stuck(1); len(got) != 1 || !strings.HasPrefix(got[0], "b: task t_9 has been running") {
		t.Errorf("stuck = %q", got)
	}
}
