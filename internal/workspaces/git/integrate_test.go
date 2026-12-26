//go:build unix

package git

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// branchCommit commits name with data on a new branch and returns to the one
// that was checked out.
func branchCommit(t *testing.T, project, branch, name, data string) string {
	t.Helper()
	back := gitIn(t, project, "symbolic-ref", "--short", "HEAD")
	gitIn(t, project, "switch", "-q", "-c", branch)
	write(t, project, name, data)
	gitIn(t, project, "add", name)
	gitIn(t, project, "commit", "-q", "-m", "change "+name)
	commit := gitIn(t, project, "rev-parse", "HEAD")
	gitIn(t, project, "switch", "-q", back)
	return commit
}

func TestEnsureStartsFromBranch(t *testing.T) {
	t.Parallel()
	project := repo(t)
	current := gitIn(t, project, "symbolic-ref", "--short", "HEAD")
	first := gitIn(t, project, "rev-parse", "HEAD")
	base := branchCommit(t, project, "develop", "develop.txt", "develop\n")
	for _, tt := range []struct {
		name, branch, from, want, commit string
		detached, wantErr                bool
	}{
		{name: "named branch", branch: "develop", want: "develop", commit: base},
		{name: "current branch", want: current, commit: gitIn(t, project, "rev-parse", "HEAD")},
		{name: "missing branch", branch: "nope", wantErr: true},
		{name: "commit", from: base, want: current, commit: base},
		{name: "commit and branch", branch: "develop", from: first, want: "develop", commit: first},
		{name: "missing commit", from: strings.Repeat("a", 40), wantErr: true},
		{name: "detached project", detached: true, commit: gitIn(t, project, "rev-parse", "HEAD")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.detached {
				gitIn(t, project, "switch", "-q", "--detach")
			}
			path := filepath.Join(t.TempDir(), "ws")
			got, err := New().Ensure(t.Context(), project, path, tt.branch, tt.from)
			if tt.wantErr {
				if err == nil {
					t.Fatal("Ensure succeeded")
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Ensure = %q, %v; want %q", got, err, tt.want)
			}
			if head := gitIn(t, path, "rev-parse", "HEAD"); head != tt.commit {
				t.Errorf("workspace starts at %s, want %s", head, tt.commit)
			}
		})
	}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		squash    bool
		data      string // develop's version of the file the work adds
		merged    bool   // develop already has the commit
		conflicts []string
	}{
		{name: "merge"},
		{name: "squash", squash: true},
		{name: "already merged", merged: true},
		{name: "same content", data: "work\n"},
		{name: "conflict", data: "other\n", conflicts: []string{"work file.txt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w, project := New(), repo(t)
			work := branchCommit(t, project, "work", "work file.txt", "work\n")
			switch {
			case tt.merged:
				gitIn(t, project, "branch", "develop", work)
			case tt.data != "":
				branchCommit(t, project, "develop", "work file.txt", tt.data)
			default:
				branchCommit(t, project, "develop", "develop.txt", "develop\n")
			}
			before := gitIn(t, project, "rev-parse", "develop")
			tip, merged, err := w.Merge(t.Context(), project, "develop", work, "Add work", tt.squash)
			if after := gitIn(t, project, "rev-parse", "develop"); after != before {
				t.Fatalf("Merge moved develop to %s", after)
			}
			var conflict *workspaces.ConflictError
			if errors.As(err, &conflict) || tt.conflicts != nil {
				if conflict == nil || !reflect.DeepEqual(conflict.Files, tt.conflicts) {
					t.Fatalf("Merge error = %v, want conflicts in %q", err, tt.conflicts)
				}
				return
			}
			if err != nil || tip != before {
				t.Fatalf("Merge = %q, %q, %v", tip, merged, err)
			}
			if tt.merged || tt.data != "" {
				if merged != tip {
					t.Fatalf("Merge built %s although develop has the work", merged)
				}
				return
			}
			want := before
			if !tt.squash {
				want += " " + work
			}
			if parents := gitIn(t, project, "log", "-1", "--format=%P", merged); parents != want {
				t.Errorf("parents = %q, want %q", parents, want)
			}
			if files := gitIn(t, project, "ls-tree", "--name-only", merged); !strings.Contains(files, "develop.txt") || !strings.Contains(files, "work file.txt") {
				t.Errorf("merged files = %q", files)
			}
		})
	}
}

func TestChangedFiles(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]string{
		" M a.go\n":                                    "a.go",
		"?? new file.txt\nR  old.go -> b.go\n":         "new file.txt, old.go -> b.go",
		"?? a\n?? b\n?? c\n":                           "a, b, c",
		" D a\n?? b/\nA  c\n M d\n?? \"\\303\\261\"\n": "a, b/, c, and 2 more",
	} {
		if got := changedFiles(status); got != want {
			t.Errorf("changedFiles(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestLand(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// prepare returns the checkout of develop, if any.
		prepare func(t *testing.T, project string) string
		moved   bool
		wantErr string
		// untracked is what git status shows of the checkout afterwards.
		untracked string
	}{
		{name: "not checked out", prepare: func(*testing.T, string) string { return "" }},
		{name: "clean checkout", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			return project
		}},
		{name: "clean linked worktree", prepare: func(t *testing.T, project string) string {
			path := filepath.Join(t.TempDir(), "linked")
			gitIn(t, project, "worktree", "add", "-q", path, "develop")
			return path
		}},
		{name: "changed checkout", wantErr: "uncommitted changes (develop.txt);", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			write(t, project, "develop.txt", "edited\n")
			return project
		}},
		{name: "untracked file that the work does not touch", untracked: "?? notes.txt", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			write(t, project, "notes.txt", "mine\n")
			return project
		}},
		{name: "untracked file in the way", wantErr: "'work.txt'", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			write(t, project, "work.txt", "mine\n")
			return project
		}},
		{name: "ignored file in the way", wantErr: "work.txt", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			write(t, project, ".git/info/exclude", "work.txt\n")
			write(t, project, "work.txt", "mine\n")
			return project
		}},
		{name: "rebase in progress", wantErr: "being rebased", prepare: func(t *testing.T, project string) string {
			dir := filepath.Join(project, ".git", "rebase-merge")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, dir, "head-name", "refs/heads/develop\n")
			return ""
		}},
		{name: "index locked by another git", wantErr: "index.lock", prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			write(t, project, ".git/index.lock", "")
			return project
		}},
		{name: "branch moved", moved: true, wantErr: workspaces.ErrMoved.Error(), prepare: func(t *testing.T, project string) string {
			gitIn(t, project, "switch", "-q", "develop")
			gitIn(t, project, "commit", "-q", "--allow-empty", "-m", "meanwhile")
			return project
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w, project := New(), repo(t)
			work := branchCommit(t, project, "work", "work.txt", "work\n")
			branchCommit(t, project, "develop", "develop.txt", "develop\n")
			tip, merged, err := w.Merge(t.Context(), project, "develop", work, "Add work", false)
			if err != nil {
				t.Fatal(err)
			}
			hooks := filepath.Join(t.TempDir(), "ran")
			for _, name := range []string{"post-merge", "reference-transaction", "post-checkout"} {
				write(t, project, ".git/hooks/"+name, "#!/bin/sh\necho "+name+" >> '"+hooks+"'\n")
			}
			checkout := tt.prepare(t, project)
			before := gitIn(t, project, "rev-parse", "develop")
			for _, name := range []string{"post-merge", "reference-transaction", "post-checkout"} {
				if err := os.Chmod(filepath.Join(project, ".git", "hooks", name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err = w.Land(t.Context(), project, "develop", tip, merged)
			if _, statErr := os.Stat(hooks); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("a project hook ran: %v", statErr)
			}
			after := gitIn(t, project, "rev-parse", "develop")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || errors.Is(err, workspaces.ErrMoved) != tt.moved {
					t.Fatalf("Land = %v, want %q", err, tt.wantErr)
				}
				if after != before {
					t.Errorf("develop moved to %s", after)
				}
				if data, err := os.ReadFile(filepath.Join(project, "work.txt")); err == nil && string(data) != "mine\n" {
					t.Errorf("work.txt was overwritten with %q", data)
				}
				return
			}
			if err != nil || after != merged {
				t.Fatalf("Land = %v, develop at %s, want %s", err, after, merged)
			}
			if checkout != "" {
				if status := gitIn(t, checkout, "status", "--porcelain"); status != tt.untracked {
					t.Errorf("checkout after Land has %q, want %q", status, tt.untracked)
				}
				if data, err := os.ReadFile(filepath.Join(checkout, "work.txt")); err != nil || string(data) != "work\n" {
					t.Errorf("work.txt = %q, %v", data, err)
				}
			}
			if err := w.Land(t.Context(), project, "develop", tip, merged); !errors.Is(err, workspaces.ErrMoved) {
				t.Errorf("Land from an old tip = %v", err)
			}
		})
	}
}

func TestDeleteBranch(t *testing.T) {
	t.Parallel()
	w, project := New(), repo(t)
	work := branchCommit(t, project, "work", "work.txt", "work\n")
	if err := w.DeleteBranch(t.Context(), project, "work", gitIn(t, project, "rev-parse", "HEAD")); err == nil {
		t.Error("deleted a branch that moved")
	}
	path := filepath.Join(t.TempDir(), "linked")
	gitIn(t, project, "worktree", "add", "-q", path, "work")
	if err := w.DeleteBranch(t.Context(), project, "work", work); err == nil {
		t.Error("deleted a checked out branch")
	}
	gitIn(t, project, "worktree", "remove", path)
	for range 2 {
		if err := w.DeleteBranch(t.Context(), project, "work", work); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.BranchTip(t.Context(), project, "work"); err == nil {
		t.Error("branch still exists")
	}
}

func TestBranchTipRejectsOtherNames(t *testing.T) {
	t.Parallel()
	project := repo(t)
	gitIn(t, project, "branch", "develop")
	gitIn(t, project, "symbolic-ref", "refs/heads/alias", "refs/heads/develop")
	for _, name := range []string{"", "Develop", "alias", "@{-1}", "refs/heads/develop", "-d", "dev*"} {
		if tip, err := New().BranchTip(t.Context(), project, name); err == nil {
			t.Errorf("BranchTip(%q) = %s", name, tip)
		}
	}
}
