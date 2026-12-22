//go:build unix

package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// testEnv returns the ambient environment without GIT_* variables plus a fixed
// Git configuration, so developer or CI settings cannot change test results.
func testEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			env = append(env, entry)
		}
	}
	return append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z")
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func TestLifecycleAndEvidence(t *testing.T) {
	ctx := context.Background()
	project := repo(t)
	root := t.TempDir()
	path := filepath.Join(root, "ws", "task")
	artifacts := filepath.Join(root, "artifacts")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	w := New()
	if _, err := w.Ensure(ctx, project, path, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Ensure(ctx, project, path, ""); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	base, err := w.Base(ctx, path, artifacts, true)
	if err != nil || base != gitIn(t, project, "rev-parse", "HEAD") {
		t.Fatalf("Base = %q, %v", base, err)
	}
	if again, err := w.Base(ctx, path, artifacts, false); err != nil || again != base {
		t.Fatalf("recorded Base = %q, %v", again, err)
	}
	empty, err := w.Evidence(ctx, path, artifacts, base)
	if err != nil || len(empty) != 0 {
		t.Fatalf("clean evidence = %q, %v", empty, err)
	}
	if err := os.WriteFile(filepath.Join(path, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diff, err := w.Evidence(ctx, path, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"a/a.txt", "+two", "new.txt", "+fresh"} {
		if !bytes.Contains(diff, []byte(want)) {
			t.Errorf("evidence lacks %q:\n%s", want, diff)
		}
	}
	if staged := gitIn(t, path, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("evidence staged changes in worktree: %q", staged)
	}
	if entries, _ := os.ReadDir(artifacts); len(entries) != 1 || entries[0].Name() != "base" {
		t.Errorf("artifacts not clean: %v", entries)
	}
	if err := w.Remove(ctx, project, path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("workspace still exists: %v", err)
	}
	if err := w.Remove(ctx, project, path); err != nil {
		t.Fatalf("second Remove: %v", err)
	}
}

func TestRecoverCommit(t *testing.T) {
	ctx := context.Background()
	project, artifacts := repo(t), t.TempDir()
	gitIn(t, project, "config", "user.name", "Recovery User")
	gitIn(t, project, "config", "user.email", "recovery@example.test")
	path := filepath.Join(t.TempDir(), "workspace")
	w := New()
	if _, err := w.Ensure(ctx, project, path, ""); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanges(ctx, path); err != nil || changed {
		t.Fatalf("clean workspace: changed=%v, err=%v", changed, err)
	}
	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanges(ctx, path); err != nil || !changed {
		t.Fatalf("dirty workspace: changed=%v, err=%v", changed, err)
	}
	const branch = "goworker/t_0001-recovered"
	commit, err := w.RecoverCommit(ctx, project, path, artifacts, branch)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, project, "show", branch+":new.txt"); got != "recovered" {
		t.Fatalf("recovered content = %q", got)
	}
	if got := gitIn(t, project, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", commit); got != "Recovery User <recovery@example.test>\nRecovery User <recovery@example.test>" {
		t.Fatalf("recovered identity = %q", got)
	}
	if got := gitIn(t, path, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("workspace index changed: %q", got)
	}
	if _, err := w.RecoverCommit(ctx, project, path, artifacts, branch); err == nil {
		t.Fatal("existing branch was overwritten")
	}
	if err := os.Remove(filepath.Join(path, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RecoverCommit(ctx, project, path, artifacts, "goworker/clean-recovered"); err != nil {
		t.Fatalf("clean recovery: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.RecoverCommit(cancelled, project, path, artifacts, "goworker/cancelled"); err == nil {
		t.Fatal("cancelled recovery succeeded")
	}
}

func TestDeliverMatchesEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	project, artifacts := repo(t), t.TempDir()
	path := filepath.Join(t.TempDir(), "workspace")
	w := New()
	if _, err := w.Ensure(ctx, project, path, ""); err != nil {
		t.Fatal(err)
	}
	base := gitIn(t, project, "rev-parse", "HEAD")
	head := gitIn(t, project, "symbolic-ref", "HEAD")
	if err := os.WriteFile(filepath.Join(project, ".git", "info", "exclude"), []byte("ignored.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"a.txt": "changed\n", "new.txt": "new\n", "binary.dat": "\x00\xff\x01", "ignored.txt": "ignored\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(path, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hook := filepath.Join(project, ".git", "hooks", "reference-transaction")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	evidence, err := w.Evidence(ctx, path, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "goworker/t_0001"
	commit, err := w.Deliver(ctx, project, path, artifacts, base, branch, "test message")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "diff", base, branch, "--binary")
	cmd.Dir, cmd.Env = project, testEnv()
	diff, err := cmd.Output()
	if err != nil || !bytes.Equal(diff, evidence) {
		t.Fatalf("delivered diff = %q, %v; evidence = %q", diff, err, evidence)
	}
	if !bytes.Contains(diff, []byte("+++ b/new.txt")) || !bytes.Contains(diff, []byte("GIT binary patch")) ||
		bytes.Contains(diff, []byte("ignored.txt")) {
		t.Errorf("delivered diff did not preserve file selection and kinds: %q", diff)
	}
	if got := gitIn(t, project, "show", "-s", "--format=%P%n%an <%ae>%n%cn <%ce>%n%s", commit); got !=
		base+"\ngoworker <goworker@localhost>\ngoworker <goworker@localhost>\ntest message" {
		t.Errorf("delivery metadata = %q", got)
	}
	if got := gitIn(t, project, "symbolic-ref", "HEAD"); got != head {
		t.Errorf("project HEAD = %q, want %q", got, head)
	}
	if got := gitIn(t, project, "rev-parse", "HEAD"); got != base {
		t.Errorf("project revision = %q, want %q", got, base)
	}
	gitIn(t, project, "diff", "--cached", "--quiet")
	if status := gitIn(t, project, "status", "--porcelain"); status != "" {
		t.Errorf("project checkout changed: %q", status)
	}
	gitIn(t, path, "diff", "--cached", "--quiet")
	if err := os.Remove(filepath.Join(path, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Deliver(ctx, project, path, artifacts, base, branch, "test message"); err == nil {
		t.Fatal("delivery replaced an existing branch")
	}
	if got := gitIn(t, project, "rev-parse", branch); got != commit {
		t.Errorf("existing branch = %q, want %q", got, commit)
	}
	if entries, err := os.ReadDir(artifacts); err != nil || len(entries) != 0 {
		t.Errorf("temporary indexes remain: %v, %v", entries, err)
	}
}

func TestDeliverRejectsEmptyAndInvalidBranches(t *testing.T) {
	ctx := context.Background()
	project, artifacts := repo(t), t.TempDir()
	base := gitIn(t, project, "rev-parse", "HEAD")
	w := New()
	if _, err := w.Deliver(ctx, project, project, artifacts, base, "goworker/empty", "test message"); !errors.Is(err, workspaces.ErrNoChanges) {
		t.Fatalf("empty delivery = %v", err)
	}
	if got := gitIn(t, project, "branch", "--list", "goworker/*"); got != "" {
		t.Errorf("empty delivery created %q", got)
	}
	if _, err := w.Deliver(ctx, project, project, artifacts, base, "goworker/..", "test message"); err == nil || errors.Is(err, workspaces.ErrNoChanges) {
		t.Fatalf("invalid branch = %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Deliver(canceled, project, project, artifacts, base, "goworker/cancelled", "test message"); err == nil {
		t.Fatal("delivery ignored cancellation")
	}
}

func TestFailures(t *testing.T) {
	ctx := context.Background()
	w := New()
	notRepo := t.TempDir()
	_, err := w.Ensure(ctx, notRepo, filepath.Join(t.TempDir(), "ws"), "")
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("Ensure outside repo = %v", err)
	}
	artifacts := t.TempDir()
	if _, err := w.Base(ctx, notRepo, artifacts, false); err == nil {
		t.Error("Base without record succeeded")
	}
	if _, err := w.Base(ctx, notRepo, artifacts, true); err == nil || !strings.Contains(err.Error(), "git rev-parse") {
		t.Errorf("Base outside repo = %v", err)
	}
	if err := os.WriteFile(filepath.Join(artifacts, "base"), []byte("zz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Base(ctx, notRepo, artifacts, false); err == nil || !strings.Contains(err.Error(), "invalid workspace base") {
		t.Errorf("invalid base = %v", err)
	}
	if _, err := w.Evidence(ctx, notRepo, artifacts, "abc"); err == nil || !strings.Contains(err.Error(), "git read-tree") {
		t.Errorf("Evidence outside repo = %v", err)
	}
	project := repo(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Ensure(cancelled, project, filepath.Join(t.TempDir(), "ws"), ""); err == nil {
		t.Error("Ensure ignored cancellation")
	}
}

func TestEvidenceLimit(t *testing.T) {
	ctx := context.Background()
	project := repo(t)
	artifacts := t.TempDir()
	w := New()
	base, err := w.Base(ctx, project, artifacts, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "big.txt"), bytes.Repeat([]byte("x\n"), maxEvidence), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = w.Evidence(ctx, project, artifacts, base)
	if err == nil || !strings.Contains(err.Error(), "capture limit") {
		t.Errorf("oversized evidence = %v", err)
	}
}

// hookRepo returns a project whose post-checkout hook writes its environment to out.
func hookRepo(t *testing.T, out string) string {
	t.Helper()
	project := repo(t)
	hook := "#!/bin/sh\nenv > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(project, ".git", "hooks", "post-checkout"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	return project
}

func TestHooksDoNotSeeNonAllowlistedEnvironment(t *testing.T) {
	t.Setenv("GOWORKER_TEST_SECRET", "hunter2")
	t.Setenv("GIT_AUTHOR_NAME", "ambient")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	out := filepath.Join(t.TempDir(), "env")
	project := hookRepo(t, out)
	if _, err := New().Ensure(context.Background(), project, filepath.Join(t.TempDir(), "ws"), ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("post-checkout hook did not run: %v", err)
	}
	env := string(data)
	if !strings.Contains(env, "PATH=") {
		t.Errorf("hook lost allowlisted PATH:\n%s", env)
	}
	for _, leaked := range []string{"GOWORKER_TEST_SECRET", "hunter2", "GIT_AUTHOR_NAME=ambient"} {
		if strings.Contains(env, leaked) {
			t.Errorf("hook environment contains %q:\n%s", leaked, env)
		}
	}
}

func TestRunKillsProcessGroupOnCancel(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The hook leaves a background child in git's process group that ignores SIGTERM.
	project := repo(t)
	hook := "#!/bin/sh\ntrap '' TERM\n(trap '' TERM; echo $$ > '" + pidFile + "'; sleep 60) &\nsleep 60\n"
	if err := os.WriteFile(filepath.Join(project, ".git", "hooks", "post-checkout"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := New().Ensure(ctx, project, filepath.Join(t.TempDir(), "ws"), "")
	if err == nil {
		t.Fatal("Ensure succeeded despite the hanging hook")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("Ensure took %s to stop", elapsed)
	}
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Skipf("hook child did not start: %v", readErr)
	}
	var pid int
	if _, err := fmt.Sscan(strings.TrimSpace(string(data)), &pid); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("background hook process %d survived cancellation", pid)
}

func TestEvidencePreservesFileKinds(t *testing.T) {
	ctx := context.Background()
	project := repo(t)
	write := func(name string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(project, name), data, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("gone.txt", []byte("bye\n"), 0o600)
	write("run.sh", []byte("echo hi\n"), 0o644)
	gitIn(t, project, "add", ".")
	gitIn(t, project, "commit", "-q", "-m", "more")
	artifacts := t.TempDir()
	w := New()
	base, err := w.Base(ctx, project, artifacts, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(project, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(project, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("bin.dat", []byte{0, 1, 2, 0xff, 0}, 0o600)
	write("with space.txt", []byte("spaced\n"), 0o600)
	write("caf\u00e9.txt", []byte("unicode\n"), 0o600)
	if err := os.Symlink("a.txt", filepath.Join(project, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := w.Evidence(ctx, project, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	// Index abbreviations depend on object IDs, so blank them before comparing.
	normalized := regexp.MustCompile(`(?m)^index [0-9a-f]+\.\.[0-9a-f]+`).ReplaceAllString(string(got), "index X..Y")
	want, err := os.ReadFile(filepath.Join("testdata", "preserve.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if normalized != string(want) {
		t.Errorf("evidence differs from testdata/preserve.golden:\n%s", normalized)
	}
}

func TestDeliverProjectIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	project, artifacts := repo(t), t.TempDir()
	gitIn(t, project, "config", "user.name", "Project User")
	gitIn(t, project, "config", "user.email", "project@example.test")
	base := gitIn(t, project, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(project, "a.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	message := "Subject\n\nTask: t_0001\nWorkflow: demo"
	commit, err := New().Deliver(ctx, project, project, artifacts, base, "goworker/t_0001", message)
	if err != nil {
		t.Fatal(err)
	}
	got := gitIn(t, project, "show", "-s", "--format=%an <%ae>%n%cn <%ce>%n%B", commit)
	want := "Project User <project@example.test>\nProject User <project@example.test>\n" + message
	if got != want {
		t.Fatalf("metadata = %q, want %q", got, want)
	}
}

func TestChangedPaths(t *testing.T) {
	path := repo(t)
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte("package example\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"old.go", "deleted.go", "edited.go"} {
		write(name)
	}
	gitIn(t, path, "add", ".")
	gitIn(t, path, "commit", "-qm", "sources")
	base := gitIn(t, path, "rev-parse", "HEAD")
	gitIn(t, path, "mv", "old.go", "new.go")
	if err := os.Remove(filepath.Join(path, "deleted.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "edited.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	write("untracked.go")
	artifacts := t.TempDir()
	before := gitIn(t, path, "status", "--porcelain")
	paths, err := New().ChangedPaths(t.Context(), path, artifacts, base)
	if err != nil || strings.Join(paths, ",") != "deleted.go,edited.go,new.go,old.go,untracked.go" {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	if after := gitIn(t, path, "status", "--porcelain"); after != before {
		t.Fatalf("status changed: %q -> %q", before, after)
	}
	if err := os.WriteFile(filepath.Join(path, ".gitignore"), []byte("go.work\ngenerated.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.work", "generated.go"} {
		write(name)
		if _, err := New().ChangedPaths(t.Context(), path, artifacts, base); err == nil || !strings.Contains(err.Error(), "ignored files") {
			t.Fatalf("ignored %s did not prevent an incomplete inventory: %v", name, err)
		}
		if err := os.Remove(filepath.Join(path, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("edited.go", filepath.Join(path, "link.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := New().ChangedPaths(t.Context(), path, artifacts, base); err == nil {
		t.Fatal("accepted a symlink named like a Go source file")
	}
}

func TestEnsureStaleRegistration(t *testing.T) {
	tests := []struct {
		name     string
		prepare  func(t *testing.T, project, path string)
		wantErr  bool
		wantFile string // a file that must exist in the worktree afterwards, empty when none
	}{
		{name: "normal add", prepare: func(*testing.T, string, string) {}, wantFile: "a.txt"},
		{name: "stale missing registration is recovered", prepare: func(t *testing.T, project, path string) {
			t.Helper()
			gitIn(t, project, "worktree", "add", "--detach", path, "HEAD")
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}, wantFile: "a.txt"},
		{name: "locked missing registration still errors", prepare: func(t *testing.T, project, path string) {
			t.Helper()
			gitIn(t, project, "worktree", "add", "--detach", path, "HEAD")
			gitIn(t, project, "worktree", "lock", path)
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}, wantErr: true},
		{name: "existing worktree is kept", prepare: func(t *testing.T, project, path string) {
			t.Helper()
			gitIn(t, project, "worktree", "add", "--detach", path, "HEAD")
			if err := os.WriteFile(filepath.Join(path, "keep.txt"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantFile: "keep.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := repo(t)
			path := filepath.Join(t.TempDir(), "workspaces", "t_0001")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			tt.prepare(t, project, path)
			_, err := New().Ensure(context.Background(), project, path, "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("Ensure error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantFile == "" {
				return
			}
			if _, err := os.Stat(filepath.Join(path, tt.wantFile)); err != nil {
				t.Fatalf("worktree lost %s: %v", tt.wantFile, err)
			}
		})
	}
}
