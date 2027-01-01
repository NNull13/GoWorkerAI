//go:build unix

package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

func commitFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", name)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// reviewed returns a project, its remote, and pull request 7 of the remote with
// the commit where it started and its last one. The project never saw it.
func reviewed(t *testing.T) (project, remote string, work workspaces.Work) {
	t.Helper()
	remote = repo(t)
	gitIn(t, remote, "branch", "-M", "main")
	project = filepath.Join(t.TempDir(), "project")
	gitIn(t, remote, "clone", "-q", remote, project)
	work.Start = commitFile(t, remote, "b.txt", "later\n")
	gitIn(t, remote, "checkout", "-q", "-b", "feature")
	commitFile(t, remote, "a.txt", "two\n")
	work.Head = commitFile(t, remote, "new.txt", "fresh\n")
	gitIn(t, remote, "update-ref", "refs/pull/7/head", work.Head)
	gitIn(t, remote, "checkout", "-q", "main")
	commitFile(t, remote, "c.txt", "after\n")
	return project, remote, work
}

func TestFindWork(t *testing.T) {
	project, remote, want := reviewed(t)
	w := New()
	for _, name := range []string{"7", " #7 "} {
		if got, err := w.FindWork(t.Context(), project, "main", name); err != nil || got != want {
			t.Errorf("FindWork(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	if refs := gitIn(t, project, "for-each-ref", "--format=%(refname)", "refs/pull", "refs/tags", "refs/goworker"); refs != "" {
		t.Errorf("the project has new refs: %s", refs)
	}
	for name, part := range map[string]string{
		"":                                     "no branch or pull request",
		"8":                                    "no pull request #8",
		"feature":                              "git fetch",
		"a..b":                                 "not a branch",
		"main":                                 "has no changes",
		"https://github.com/octo/other/pull/7": "belongs to octo/other",
	} {
		if _, err := w.FindWork(t.Context(), project, "main", name); err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("FindWork(%q) error = %v, want %q", name, err, part)
		}
	}
	gitIn(t, project, "fetch", "-q")
	for _, name := range []string{"feature", "origin/feature"} {
		if got, err := w.FindWork(t.Context(), project, "main", name); err != nil || got != want {
			t.Errorf("FindWork(%q) = %v, %v; want %v", name, got, err, want)
		}
	}

	// A pull request into another branch starts where it left that one.
	gitIn(t, remote, "checkout", "-q", "-b", "stacked", "feature")
	head := commitFile(t, remote, "top.txt", "top\n")
	merge := gitIn(t, remote, "commit-tree", "-p", want.Head, "-p", head, "-m", "trial", head+"^{tree}")
	gitIn(t, remote, "update-ref", "refs/pull/9/head", head)
	gitIn(t, remote, "update-ref", "refs/pull/9/merge", merge)
	if got, err := w.FindWork(t.Context(), project, "main", "9"); err != nil || got != (workspaces.Work{Start: want.Head, Head: head}) {
		t.Errorf("FindWork of a stacked pull request = %v, %v", got, err)
	}
}

func TestEnsureWork(t *testing.T) {
	project, _, _ := reviewed(t)
	w, root := New(), t.TempDir()
	path, artifacts := filepath.Join(root, "ws"), filepath.Join(root, "artifacts")
	if err := os.Mkdir(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	work, err := w.FindWork(t.Context(), project, "main", "7")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.EnsureWork(t.Context(), project, path, "main", work); err != nil {
		t.Fatal(err)
	}
	base, err := w.Base(t.Context(), project, path, artifacts)
	if err != nil || base != work.Start {
		t.Fatalf("Base = %q, %v; want %s", base, err, work.Start)
	}
	evidence, err := w.Evidence(t.Context(), project, path, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(filepath.Join(path, workspaces.WorkDiffFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, diff := range []string{string(evidence), string(copied)} {
		if !strings.Contains(diff, "+two") || !strings.Contains(diff, "+fresh") || strings.Contains(diff, "later") || strings.Contains(diff, "after") {
			t.Errorf("the diff is not that of the pull request:\n%s", diff)
		}
	}
	deliver := func() (string, error) {
		_, commit, err := w.Deliver(t.Context(), project, path, artifacts, base, "goworker/review", "Review")
		return commit, err
	}
	if _, err := deliver(); !errors.Is(err, workspaces.ErrNoChanges) {
		t.Errorf("delivery of the work of others = %v, want no changes", err)
	}
	if err := os.WriteFile(filepath.Join(path, "a.txt"), []byte("three\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if commit, err := deliver(); err != nil || gitIn(t, project, "show", commit+":a.txt") != "three" {
		t.Errorf("delivery with a change of the task = %s, %v", commit, err)
	}
	if err := w.Remove(t.Context(), project, path); err != nil {
		t.Fatal(err)
	}
	if refs := gitIn(t, project, "for-each-ref", "--format=%(refname)", "refs/goworker"); refs != "" {
		t.Errorf("refs left behind: %s", refs)
	}
}

// A push makes the branch or brings it up to date, and never drops a commit.
func TestPush(t *testing.T) {
	project, remote, work := reviewed(t)
	w := New()
	first := gitIn(t, project, "rev-parse", "HEAD")
	next := commitFile(t, project, "mine.txt", "mine\n")
	for _, commit := range []string{first, next, next} {
		if err := w.Push(t.Context(), project, "goworker/t_0001", commit); err != nil {
			t.Fatal(err)
		}
		if got := gitIn(t, remote, "rev-parse", "goworker/t_0001"); got != commit {
			t.Errorf("remote branch = %s, want %s", got, commit)
		}
	}
	if err := w.Push(t.Context(), project, "feature", next); err == nil || gitIn(t, remote, "rev-parse", "feature") != work.Head {
		t.Errorf("a branch with other commits: %v", err)
	}
	if err := w.Push(t.Context(), project, "a..b", next); err == nil || !strings.Contains(err.Error(), "not a branch name") {
		t.Errorf("name of the branch: %v", err)
	}
}
