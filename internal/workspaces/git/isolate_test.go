//go:build unix

package git

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// task is a workspace with the paths every method needs.
type task struct {
	*Workspace
	project, path, artifacts, base string
}

func newTask(t *testing.T, project string) task {
	t.Helper()
	root := t.TempDir()
	w := task{New(), project, filepath.Join(root, "workspaces", "t_0001"), filepath.Join(root, "artifacts"), ""}
	if _, err := w.Ensure(t.Context(), project, w.path, "", ""); err != nil {
		t.Fatal(err)
	}
	w.recordBase(t)
	return w
}

func (w *task) recordBase(t *testing.T) {
	t.Helper()
	var err error
	if w.base, err = w.Base(t.Context(), w.project, w.path, w.artifacts); err != nil {
		t.Fatal(err)
	}
}

func (w *task) evidence(t *testing.T) string {
	t.Helper()
	diff, err := w.Evidence(t.Context(), w.project, w.path, w.artifacts, w.base)
	if err != nil {
		t.Fatal(err)
	}
	return string(diff)
}

func (w *task) deliver(t *testing.T) (branch, commit string) {
	t.Helper()
	branch, commit, err := w.Deliver(t.Context(), w.project, w.path, w.artifacts, w.base, "goworker/t_0001", "Do the work")
	if err != nil {
		t.Fatal(err)
	}
	return branch, commit
}

// projectState is what an agent must not change: every ref, the checkout, the
// configuration, and the list of worktrees.
func projectState(t *testing.T, project string) string {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(project, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join([]string{
		gitIn(t, project, "for-each-ref"), gitIn(t, project, "symbolic-ref", "HEAD"),
		gitIn(t, project, "status", "--porcelain"), gitIn(t, project, "worktree", "list"), string(config),
	}, "\n--\n")
}

func TestWorkspaceIsItsOwnRepository(t *testing.T) {
	t.Parallel()
	project := repo(t)
	gitIn(t, project, "tag", "v1.0.0")
	gitIn(t, project, "branch", "other")
	current := gitIn(t, project, "symbolic-ref", "--short", "HEAD")
	gitIn(t, project, "remote", "add", "origin", "https://example.invalid/x.git")
	gitIn(t, project, "config", "user.name", `Project "User" \ ;#1`)
	gitIn(t, project, "config", "core.fsmonitor", "/bin/false")
	write(t, filepath.Join(project, ".git", "info"), "exclude", "private.txt\n")
	w := newTask(t, project)

	if got := gitIn(t, w.path, "rev-parse", "--path-format=absolute", "--git-common-dir"); !strings.HasSuffix(got, "/workspaces/t_0001/.git") {
		t.Errorf("git directory = %s, want one inside the workspace", got)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"starting commit", []string{"rev-parse", "HEAD"}, w.base},
		{"detached", []string{"branch", "--show-current"}, ""},
		{"branches", []string{"for-each-ref", "--format=%(refname:short)", "refs/heads"}, current},
		{"remotes", []string{"remote"}, ""},
		{"tags", []string{"describe", "--tags"}, "v1.0.0"},
		{"identity", []string{"config", "--local", "user.name"}, `Project "User" \ ;#1`},
		{"project programs", []string{"config", "--local", "--default", "none", "core.fsmonitor"}, "none"},
		{"clean checkout", []string{"status", "--porcelain"}, ""},
		{"project excludes", []string{"check-ignore", "private.txt", ".agents/skills/x"}, "private.txt\n.agents/skills/x"},
	} {
		if got := gitIn(t, w.path, tt.args...); got != tt.want {
			t.Errorf("%s: git %v = %q, want %q", tt.name, tt.args, got, tt.want)
		}
	}
	if got := gitIn(t, project, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Errorf("the project lists the workspace:\n%s", got)
	}
	if err := w.Remove(t.Context(), project, w.path); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, project, "for-each-ref", "refs/goworker"); got != "" {
		t.Errorf("refs left in the project: %q", got)
	}
}

// TestAgentGitStaysInTheWorkspace replays what a real agent did, and worse.
func TestAgentGitStaysInTheWorkspace(t *testing.T) {
	t.Parallel()
	project := repo(t)
	current := gitIn(t, project, "symbolic-ref", "--short", "HEAD")
	branchCommit(t, project, "develop", "develop.txt", "develop\n")
	w := newTask(t, project)
	before := projectState(t, project)

	gitIn(t, w.path, "checkout", "-q", "-b", "goworker/t_0001")
	write(t, w.path, "a.txt", "committed\n")
	gitIn(t, w.path, "commit", "-qam", "agent commit")
	gitIn(t, w.path, "branch", "-f", current, "HEAD")
	gitIn(t, w.path, "branch", "-D", current)
	gitIn(t, w.path, "branch", "develop")
	gitIn(t, w.path, "update-ref", "refs/heads/other", "HEAD")
	gitIn(t, w.path, "stash", "list")
	gitIn(t, w.path, "reflog", "expire", "--expire=now", "--all")
	gitIn(t, w.path, "gc", "-q", "--prune=now")
	gitIn(t, w.path, "config", "user.name", "agent")
	if after := projectState(t, project); after != before {
		t.Fatalf("the agent changed the project:\n%s\nbefore:\n%s", after, before)
	}

	commit := gitIn(t, w.path, "rev-parse", "HEAD")
	branch, delivered := w.deliver(t)
	if branch != "goworker/t_0001" || gitIn(t, project, "rev-parse", branch+"^") != w.base || gitIn(t, project, "show", branch+":a.txt") != "committed" {
		t.Errorf("delivered %s at %s", branch, delivered)
	}
	cmd := exec.Command("git", "cat-file", "-e", commit)
	cmd.Dir, cmd.Env = project, testEnv()
	if cmd.Run() == nil {
		t.Error("the agent's own commit reached the project")
	}
}

// TestWorkspaceRepositoryRunsNothing configures the workspace's repository to
// run a program at every occasion git offers, then uses the workspace.
func TestWorkspaceRepositoryRunsNothing(t *testing.T) {
	t.Parallel()
	hooks := []string{"post-index-change", "reference-transaction", "pre-commit", "commit-msg", "post-commit", "post-checkout", "pre-auto-gc", "fsmonitor-watchman"}
	for _, tt := range []struct {
		name string
		// arm prepares the attack; program leaves a mark when it runs.
		arm func(t *testing.T, w task, program string)
		// proof is a git command that runs the program in the workspace, to
		// show that the attack is real. Empty for keys git reads elsewhere.
		proof []string
	}{
		{"core.fsmonitor", set("core.fsmonitor"), []string{"status"}},
		{"core.hooksPath", func(t *testing.T, w task, program string) {
			dir := t.TempDir()
			for _, hook := range hooks {
				link(t, program, filepath.Join(dir, hook))
			}
			gitIn(t, w.path, "config", "core.hooksPath", dir)
		}, []string{"add", "."}},
		{"hooks", func(t *testing.T, w task, program string) {
			for _, hook := range hooks {
				link(t, program, filepath.Join(w.path, ".git", "hooks", hook))
			}
		}, []string{"add", "."}},
		{"filter.clean", func(t *testing.T, w task, program string) {
			set("filter.evil.clean")(t, w, program)
			write(t, w.path, ".gitattributes", "* filter=evil\n")
		}, []string{"add", "."}},
		{"filter.process", func(t *testing.T, w task, program string) {
			set("filter.evil.process")(t, w, program)
			write(t, filepath.Join(w.path, ".git", "info"), "attributes", "* filter=evil\n")
		}, []string{"add", "."}},
		{"filter.smudge", func(t *testing.T, w task, program string) {
			set("filter.evil.smudge")(t, w, program)
			write(t, w.path, ".gitattributes", "* filter=evil\n")
		}, []string{"checkout", "-f", "HEAD~0", "--", "a.txt"}},
		{"diff.external", set("diff.external"), []string{"diff"}},
		{"diff.command", func(t *testing.T, w task, program string) {
			set("diff.evil.command")(t, w, program)
			write(t, w.path, ".gitattributes", "* diff=evil\n")
		}, []string{"diff"}},
		{"diff.textconv", func(t *testing.T, w task, program string) {
			set("diff.evil.textconv")(t, w, program)
			write(t, w.path, ".gitattributes", "* diff=evil\n")
		}, []string{"diff"}},
		{"include.path", func(t *testing.T, w task, program string) {
			write(t, w.path, "included", "[core]\n\tfsmonitor = "+program+"\n")
			gitIn(t, w.path, "config", "include.path", "../included")
		}, []string{"status"}},
		{"config.worktree", func(t *testing.T, w task, program string) {
			gitIn(t, w.path, "config", "extensions.worktreeConfig", "true")
			gitIn(t, w.path, "config", "--worktree", "core.fsmonitor", program)
		}, []string{"status"}},
		{"gpg.program", func(t *testing.T, w task, program string) {
			gitIn(t, w.path, "config", "commit.gpgSign", "true")
			set("gpg.program")(t, w, program)
		}, []string{"commit", "-qam", "signed"}},
		{"core.sshCommand", func(t *testing.T, w task, program string) {
			gitIn(t, w.path, "config", "remote.origin.url", "ssh://example.invalid/x")
			set("core.sshCommand")(t, w, program)
		}, []string{"fetch", "origin"}},
		{"credential.helper", set("credential.helper"), []string{"-c", "credential.interactive=false", "credential", "fill"}},
		{"lazy fetch", func(t *testing.T, w task, program string) {
			gitIn(t, w.path, "config", "core.repositoryFormatVersion", "1")
			gitIn(t, w.path, "config", "extensions.partialClone", "origin")
			gitIn(t, w.path, "config", "remote.origin.promisor", "true")
			gitIn(t, w.path, "config", "protocol.ext.allow", "always")
			gitIn(t, w.path, "config", "remote.origin.url", "ext::"+program)
			write(t, filepath.Join(w.path, ".git", "objects", "info"), "alternates", "")
		}, []string{"cat-file", "-p", strings.Repeat("1", 40)}},
		{"core.pager", set("core.pager"), nil},
		{"core.editor", set("core.editor"), nil},
		{"core.askPass", set("core.askPass"), nil},
		{"alias", func(t *testing.T, w task, program string) {
			for _, name := range []string{"add", "diff", "read-tree", "write-tree"} {
				gitIn(t, w.path, "config", "alias."+name, "!"+program)
			}
		}, nil},
		{"nested repository", func(t *testing.T, w task, program string) {
			nested := filepath.Join(w.path, "nested")
			gitIn(t, w.path, "clone", "-q", w.path, nested)
			armRepository(t, nested, program)
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTask(t, repo(t))
			mark := filepath.Join(t.TempDir(), "ran")
			program := filepath.Join(t.TempDir(), "program")
			if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$0\" >> '"+mark+"'\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			tt.arm(t, w, program)
			write(t, w.path, "a.txt", "changed\n")
			_ = os.Remove(mark)
			w.useAll(t)
			if ran, err := os.ReadFile(mark); err == nil {
				t.Fatalf("the daemon ran %s", ran)
			}
			if tt.proof == nil {
				return
			}
			w = newTask(t, repo(t))
			tt.arm(t, w, program)
			write(t, w.path, "a.txt", "changed\n")
			_ = os.Remove(mark)
			cmd := exec.Command("git", tt.proof...)
			cmd.Dir, cmd.Env = w.path, testEnv()
			cmd.Stdin = strings.NewReader("protocol=https\nhost=example.invalid\n\n")
			out, _ := cmd.CombinedOutput()
			if missing(mark) {
				t.Errorf("git %v in the workspace did not run the program, so the case proves nothing: %s", tt.proof, out)
			}
		})
	}
}

// useAll runs every daemon operation on the workspace.
func (w *task) useAll(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	w.recordBase(t)
	if diff := w.evidence(t); !strings.Contains(diff, "+changed") {
		t.Errorf("evidence lacks the change:\n%s", diff)
	}
	if changed, err := w.HasChanges(ctx, w.project, w.path, w.artifacts); err != nil || !changed {
		t.Errorf("HasChanges = %v, %v", changed, err)
	}
	// The inventory may be refused, for example for a nested repository.
	_, _ = w.ChangedPaths(ctx, w.project, w.path, w.artifacts, w.base)
	w.deliver(t)
	if _, _, err := w.RecoverCommit(ctx, w.project, w.path, w.artifacts, "goworker/t_0001-recovered"); err != nil {
		t.Error(err)
	}
	if err := w.Remove(ctx, w.project, w.path); err != nil {
		t.Error(err)
	}
}

// set points one configuration key of the workspace at the program.
func set(key string) func(*testing.T, task, string) {
	return func(t *testing.T, w task, program string) {
		t.Helper()
		gitIn(t, w.path, "config", key, program)
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// armRepository makes the repository in dir run program on a status or an add.
func armRepository(t *testing.T, dir, program string) {
	t.Helper()
	gitIn(t, dir, "config", "filter.evil.clean", program)
	write(t, filepath.Join(dir, ".git", "info"), "attributes", "* filter=evil\n")
	// The size stays the same, so git has to read the file to compare it.
	write(t, dir, "a.txt", "two\n")
	gitIn(t, dir, "config", "core.fsmonitor", program)
}

// TestProjectProgramsStayOutOfTheWorkspace covers settings of the project that
// name files relative to the checkout: in a workspace an agent wrote those.
func TestProjectProgramsStayOutOfTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, key, value, file string }{
		{"hooks", "core.hooksPath", ".githooks", "post-index-change"},
		{"fsmonitor", "core.fsmonitor", ".githooks/fsmonitor", "fsmonitor"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := repo(t)
			gitIn(t, project, "config", tt.key, tt.value)
			w := newTask(t, project)
			mark := filepath.Join(t.TempDir(), "ran")
			if err := os.Mkdir(filepath.Join(w.path, ".githooks"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(w.path, ".githooks", tt.file), []byte("#!/bin/sh\ntouch '"+mark+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, w.path, "a.txt", "changed\n")
			w.useAll(t)
			if !missing(mark) {
				t.Fatal("the daemon ran a program from the workspace")
			}
		})
	}
}

// TestSubmoduleIsNotEntered covers a submodule of the project whose copy in the
// workspace the agent turned into a repository that runs programs.
func TestSubmoduleIsNotEntered(t *testing.T) {
	t.Parallel()
	project, library := repo(t), repo(t)
	gitIn(t, project, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", library, "lib")
	gitIn(t, project, "config", "submodule.recurse", "true")
	gitIn(t, project, "commit", "-qm", "add lib")
	module, err := os.ReadFile(filepath.Join(project, ".git", "modules", "lib", "config"))
	if err != nil {
		t.Fatal(err)
	}
	w := newTask(t, project)
	mark := filepath.Join(t.TempDir(), "ran")
	program := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch '"+mark+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, w.path, "clone", "-q", library, "lib")
	armRepository(t, filepath.Join(w.path, "lib"), program)
	_ = os.Remove(mark)
	write(t, w.path, "a.txt", "changed\n")
	if diff := w.evidence(t); strings.Contains(diff, "lib") {
		t.Errorf("evidence reports a submodule at its own commit:\n%s", diff)
	}
	w.useAll(t)
	if !missing(mark) {
		t.Fatal("the daemon entered the submodule")
	}
	if after, err := os.ReadFile(filepath.Join(project, ".git", "modules", "lib", "config")); err != nil || !bytes.Equal(after, module) {
		t.Errorf("submodule configuration of the project = %q, %v; want %q", after, err, module)
	}
}

// TestEvidenceIgnoresTheWorkspaceRepository checks that nothing an agent does
// to its own repository changes what a reviewer sees or what is delivered.
func TestEvidenceIgnoresTheWorkspaceRepository(t *testing.T) {
	t.Parallel()
	info := func(name, data string) func(*testing.T, task) {
		return func(t *testing.T, w task) { write(t, filepath.Join(w.path, ".git", "info"), name, data) }
	}
	for _, tt := range []struct {
		name   string
		tamper func(t *testing.T, w task)
	}{
		{"commit the work", func(t *testing.T, w task) {
			gitIn(t, w.path, "add", ".")
			gitIn(t, w.path, "commit", "-qm", "hidden")
		}},
		{"rewrite HEAD", func(t *testing.T, w task) {
			gitIn(t, w.path, "checkout", "-q", "--orphan", "fresh")
		}},
		{"replace the base", func(t *testing.T, w task) {
			gitIn(t, w.path, "add", ".")
			gitIn(t, w.path, "commit", "-qm", "hidden")
			gitIn(t, w.path, "replace", w.base, "HEAD")
		}},
		{"excludes", info("exclude", "*\n")},
		{"attributes", info("attributes", "* -diff -text eol=crlf\n")},
		{"excludes file", func(t *testing.T, w task) {
			everything := filepath.Join(t.TempDir(), "everything")
			write(t, filepath.Dir(everything), "everything", "*\n")
			gitIn(t, w.path, "config", "core.excludesFile", everything)
		}},
		{"diff settings", func(t *testing.T, w task) {
			gitIn(t, w.path, "config", "diff.noprefix", "true")
			gitIn(t, w.path, "config", "diff.context", "0")
			gitIn(t, w.path, "config", "core.autocrlf", "input")
		}},
		{"other files", func(t *testing.T, w task) {
			gitIn(t, w.path, "config", "core.worktree", t.TempDir())
		}},
		{"index flags", func(t *testing.T, w task) {
			gitIn(t, w.path, "update-index", "--assume-unchanged", "a.txt")
			gitIn(t, w.path, "update-index", "--skip-worktree", "a.txt")
		}},
		{"sparse checkout", func(t *testing.T, w task) {
			gitIn(t, w.path, "config", "core.sparseCheckout", "true")
			info("sparse-checkout", "/nothing\n")(t, w)
		}},
		{"grafts and shallow", func(t *testing.T, w task) {
			info("grafts", w.base+"\n")(t, w)
			write(t, filepath.Join(w.path, ".git"), "shallow", w.base+"\n")
		}},
		{"alternates", func(t *testing.T, w task) {
			write(t, filepath.Join(w.path, ".git", "objects", "info"), "alternates", "/nonexistent\n")
		}},
		{"broken configuration", func(t *testing.T, w task) {
			write(t, filepath.Join(w.path, ".git"), "config", "[broken\n")
		}},
		{"no repository", func(t *testing.T, w task) {
			if err := os.RemoveAll(filepath.Join(w.path, ".git")); err != nil {
				t.Fatal(err)
			}
		}},
		{"another repository", func(t *testing.T, w task) {
			if err := os.RemoveAll(filepath.Join(w.path, ".git")); err != nil {
				t.Fatal(err)
			}
			write(t, w.path, ".git", "gitdir: "+filepath.Join(repo(t), ".git")+"\n")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTask(t, repo(t))
			write(t, w.path, "a.txt", "changed\n")
			write(t, w.path, "new.txt", "new\n")
			want := w.evidence(t)
			if !strings.Contains(want, "+changed") || !strings.Contains(want, "+new") {
				t.Fatalf("evidence = %s", want)
			}
			tt.tamper(t, w)
			w.recordBase(t)
			if got := w.evidence(t); got != want {
				t.Errorf("evidence changed to:\n%s\nwant:\n%s", got, want)
			}
			branch, _ := w.deliver(t)
			if got := gitIn(t, w.project, "diff", "--binary", w.base, branch); got != strings.TrimSpace(want) {
				t.Errorf("delivered:\n%s\nwant:\n%s", got, want)
			}
			if err := w.Remove(t.Context(), w.project, w.path); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDeliverTakesTheNextFreeName(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		taken []string // branches that exist already
		again bool     // the same delivery ran before
		want  string
	}{
		{name: "free", want: "goworker/t_0001"},
		{name: "taken", taken: []string{"goworker/t_0001"}, want: "goworker/t_0001-2"},
		{name: "taken twice", taken: []string{"goworker/t_0001", "goworker/t_0001-2"}, want: "goworker/t_0001-3"},
		{name: "taken as a folder", taken: []string{"goworker/t_0001/x"}, want: "goworker/t_0001-2"},
		{name: "own result", again: true, want: "goworker/t_0001"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTask(t, repo(t))
			write(t, w.path, "a.txt", "changed\n")
			for _, branch := range tt.taken {
				gitIn(t, w.project, "branch", branch)
			}
			first := ""
			if tt.again {
				_, first = w.deliver(t)
			}
			branch, commit := w.deliver(t)
			if branch != tt.want || gitIn(t, w.project, "rev-parse", branch) != commit || (first != "" && commit != first) {
				t.Errorf("delivered %s at %s, want %s (first %s)", branch, commit, tt.want, first)
			}
			for _, branch := range tt.taken {
				if got := gitIn(t, w.project, "rev-parse", branch); got != w.base {
					t.Errorf("existing branch %s moved to %s", branch, got)
				}
			}
		})
	}
}

func TestBaseSurvivesPruningInTheProject(t *testing.T) {
	t.Parallel()
	project := repo(t)
	current := gitIn(t, project, "symbolic-ref", "--short", "HEAD")
	gitIn(t, project, "switch", "-q", "-c", "topic")
	write(t, project, "a.txt", "topic\n")
	gitIn(t, project, "commit", "-qam", "topic")
	w := newTask(t, project)
	gitIn(t, project, "switch", "-q", current)
	gitIn(t, project, "branch", "-D", "topic")
	prune := func() {
		gitIn(t, project, "reflog", "expire", "--expire=now", "--all")
		gitIn(t, project, "gc", "-q", "--prune=now")
	}
	prune()
	gitIn(t, w.path, "fsck", "--connectivity-only")
	write(t, w.path, "a.txt", "changed\n")
	if diff := w.evidence(t); !strings.Contains(diff, "-topic") {
		t.Errorf("evidence = %s", diff)
	}
	if err := w.Remove(t.Context(), project, w.path); err != nil {
		t.Fatal(err)
	}
	prune()
	cmd := exec.Command("git", "cat-file", "-e", w.base)
	cmd.Dir, cmd.Env = project, testEnv()
	if cmd.Run() == nil {
		t.Error("the project still keeps the starting commit of a removed workspace")
	}
}

// TestLinkedWorktree covers a workspace that an earlier version created.
func TestLinkedWorktree(t *testing.T) {
	t.Parallel()
	project, root := repo(t), t.TempDir()
	base := gitIn(t, project, "rev-parse", "HEAD")
	w := task{New(), project, filepath.Join(root, "workspaces", "t_0001"), filepath.Join(root, "artifacts"), base}
	gitIn(t, project, "worktree", "add", "-q", "--detach", w.path, "HEAD")
	if err := os.Mkdir(w.artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, w.artifacts, "base", base+"\n")
	write(t, w.path, "a.txt", "changed\n")
	if _, err := w.Ensure(t.Context(), project, w.path, "", ""); err != nil {
		t.Fatal(err)
	}
	w.useAll(t)
	if got := gitIn(t, project, "show", "goworker/t_0001:a.txt"); got != "changed" {
		t.Errorf("delivered content = %q", got)
	}
	if got := gitIn(t, project, "worktree", "list", "--porcelain"); !missing(w.path) || strings.Count(got, "worktree ") != 1 {
		t.Errorf("the linked worktree remains:\n%s", got)
	}
}

func TestEnsureFinishesAnInterruptedCreation(t *testing.T) {
	t.Parallel()
	project := repo(t)
	path := filepath.Join(t.TempDir(), "workspaces", "t_0001")
	if err := os.MkdirAll(filepath.Join(partial(path), ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := New()
	if _, err := w.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if missing(filepath.Join(path, "a.txt")) || !missing(partial(path)) {
		t.Error("the leftover of the first try was not replaced")
	}
	if err := os.Rename(path, partial(path)); err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(t.Context(), project, path); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, project, "for-each-ref", "refs/goworker"); got != "" || !missing(partial(path)) {
		t.Errorf("Remove left refs %q or files", got)
	}
}

// A daemon was killed, and the git that it ran still writes in the workspace
// that it was creating.
func TestCreationWaitsForTheGitOfAKilledDaemon(t *testing.T) {
	t.Parallel()
	project := repo(t)
	path := filepath.Join(t.TempDir(), "workspaces", "t_0001")
	left := filepath.Join(partial(path), ".git")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	killed, _, err := openRepository(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	ctx, _, err := killed.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	output, stdout := io.Pipe()
	ended := make(chan error, 1)
	go func() {
		err := runTo(ctx, stdout, project, nil, "-c", `alias.write=!f() { touch "$1/started"; echo; for i in $(seq 200); do mkdir -p "$1/$i" && touch "$1/$i/file"; sleep 0.002; done; }; f`, "write", left)
		ended <- err
	}()
	if _, err := output.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// The death of a daemon closes its files, and only its git holds the lock.
	if err := ctx.Value(lockKey{}).(*os.File).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := New().Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	default:
		t.Error("the workspace was created while the other git ran")
	}
	if !missing(partial(path)) || !missing(filepath.Join(path, ".git", "started")) {
		t.Error("the workspace has files of the other git")
	}
}

func TestEnsureProjectKinds(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		make func(t *testing.T, source string) string
		want string // a git command's output in the workspace: the number of commits
	}{
		{"plain", func(_ *testing.T, source string) string { return source }, "2"},
		{"linked worktree", func(t *testing.T, source string) string {
			path := filepath.Join(t.TempDir(), "linked")
			gitIn(t, source, "worktree", "add", "-q", "--detach", path)
			return path
		}, "2"},
		{"shallow clone", func(t *testing.T, source string) string {
			path := filepath.Join(t.TempDir(), "shallow")
			gitIn(t, source, "clone", "-q", "--depth=1", "file://"+source, path)
			return path
		}, "1"},
		{"clone with alternates", func(t *testing.T, source string) string {
			path := filepath.Join(t.TempDir(), "shared")
			gitIn(t, source, "clone", "-q", "--shared", source, path)
			return path
		}, "2"},
		{"sparse checkout", func(t *testing.T, source string) string {
			gitIn(t, source, "sparse-checkout", "set", "--no-cone", "/a.txt")
			return source
		}, "2"},
		{"sha256", func(t *testing.T, _ string) string {
			dir := t.TempDir()
			gitIn(t, dir, "init", "-q", "--object-format=sha256")
			for _, data := range []string{"one\n", "two\n"} {
				write(t, dir, "a.txt", data)
				write(t, dir, "b.txt", data)
				gitIn(t, dir, "add", ".")
				gitIn(t, dir, "commit", "-qm", "commit")
			}
			return dir
		}, "2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			source := repo(t)
			write(t, source, "b.txt", "b\n")
			gitIn(t, source, "add", ".")
			gitIn(t, source, "commit", "-qm", "second")
			w := newTask(t, tt.make(t, source))
			if got := gitIn(t, w.path, "rev-list", "--count", "HEAD"); got != tt.want {
				t.Errorf("history has %s commits, want %s", got, tt.want)
			}
			if status := gitIn(t, w.path, "status", "--porcelain"); status != "" || w.evidence(t) != "" {
				t.Errorf("a new workspace has changes: %s", status)
			}
			if missing(filepath.Join(w.path, "b.txt")) {
				t.Error("the workspace lacks a file")
			}
			write(t, w.path, "a.txt", "changed\n")
			w.deliver(t)
		})
	}
}

func TestRemoveKeepsTheWorkspaceWhenTheProjectIsGone(t *testing.T) {
	t.Parallel()
	w := newTask(t, repo(t))
	if err := os.RemoveAll(w.project); err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(context.Background(), w.project, w.path); err == nil || missing(w.path) {
		t.Errorf("Remove = %v; the workspace must stay for a later try", err)
	}
}

var _ workspaces.Workspace = task{}
