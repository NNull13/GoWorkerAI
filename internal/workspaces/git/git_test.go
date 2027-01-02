//go:build unix

package git

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

//go:embed testdata/preserve.golden
var preserveGolden string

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

// A git that was killed leaves its lock, which would stop every later one.
func TestEnsureRemovesTheLockOfAKilledGit(t *testing.T) {
	project, path := repo(t), filepath.Join(t.TempDir(), "ws")
	w := New()
	if _, err := w.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".git", "index.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	gitIn(t, path, "add", "--all")
}

// An agent can put a link to the project in the place of the repository of its workspace.
func TestEnsureKeepsTheLockOfAnotherRepository(t *testing.T) {
	t.Parallel()
	project, path := repo(t), filepath.Join(t.TempDir(), "ws")
	w := New()
	if _, err := w.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, ".git"), filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(project, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Ensure(t.Context(), project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock of the project is gone: %v", err)
	}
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
	if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	base, err := w.Base(ctx, project, path, artifacts)
	if err != nil || base != gitIn(t, project, "rev-parse", "HEAD") {
		t.Fatalf("Base = %q, %v", base, err)
	}
	if again, err := w.Base(ctx, project, path, artifacts); err != nil || again != base {
		t.Fatalf("recorded Base = %q, %v", again, err)
	}
	empty, err := w.Evidence(ctx, project, path, artifacts, base)
	if err != nil || len(empty) != 0 {
		t.Fatalf("clean evidence = %q, %v", empty, err)
	}
	if err := os.WriteFile(filepath.Join(path, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diff, err := w.Evidence(ctx, project, path, artifacts, base)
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
	if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanges(ctx, project, path, artifacts); err != nil || changed {
		t.Fatalf("clean workspace: changed=%v, err=%v", changed, err)
	}
	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanges(ctx, project, path, artifacts); err != nil || !changed {
		t.Fatalf("dirty workspace: changed=%v, err=%v", changed, err)
	}
	const branch = "goworker/t_0001-recovered"
	name, commit, err := w.RecoverCommit(ctx, project, path, artifacts, branch)
	if err != nil || name != branch {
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
	if name, again, err := w.RecoverCommit(ctx, project, path, artifacts, branch); err != nil || name != branch || again != commit {
		t.Fatalf("repeated recovery = %q, %q, %v; want the same branch and commit", name, again, err)
	}
	if err := os.Remove(filepath.Join(path, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.RecoverCommit(ctx, project, path, artifacts, "goworker/clean-recovered"); err != nil {
		t.Fatalf("clean recovery: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := w.RecoverCommit(cancelled, project, path, artifacts, "goworker/cancelled"); err == nil {
		t.Fatal("cancelled recovery succeeded")
	}
}

func TestDeliverMatchesEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	project, artifacts := repo(t), t.TempDir()
	path := filepath.Join(t.TempDir(), "workspace")
	w := New()
	if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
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
	evidence, err := w.Evidence(ctx, project, path, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "goworker/t_0001"
	name, commit, err := w.Deliver(ctx, project, path, artifacts, base, branch, "test message")
	if err != nil || name != branch {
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
	if name, _, err := w.Deliver(ctx, project, path, artifacts, base, branch, "test message"); err != nil || name != branch+"-2" {
		t.Fatalf("delivery beside an existing branch = %q, %v", name, err)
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
	if _, _, err := w.Deliver(ctx, project, project, artifacts, base, "goworker/empty", "test message"); !errors.Is(err, workspaces.ErrNoChanges) {
		t.Fatalf("empty delivery = %v", err)
	}
	if got := gitIn(t, project, "branch", "--list", "goworker/*"); got != "" {
		t.Errorf("empty delivery created %q", got)
	}
	write(t, project, "a.txt", "changed\n")
	if _, _, err := w.Deliver(ctx, project, project, artifacts, base, "goworker/..", "test message"); err == nil || errors.Is(err, workspaces.ErrNoChanges) {
		t.Fatalf("invalid branch = %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := w.Deliver(canceled, project, project, artifacts, base, "goworker/cancelled", "test message"); err == nil {
		t.Fatal("delivery ignored cancellation")
	}
}

func TestFailures(t *testing.T) {
	ctx := context.Background()
	w := New()
	notRepo := t.TempDir()
	artifacts := t.TempDir()
	if _, err := w.Base(ctx, notRepo, notRepo, artifacts); err == nil || !strings.Contains(err.Error(), "git rev-parse") {
		t.Errorf("Base outside repo = %v", err)
	}
	if err := os.WriteFile(filepath.Join(artifacts, "base"), []byte("zz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Base(ctx, notRepo, notRepo, artifacts); err == nil || !strings.Contains(err.Error(), "invalid workspace base") {
		t.Errorf("invalid base = %v", err)
	}
	if _, err := w.Evidence(ctx, notRepo, notRepo, artifacts, "abc"); err == nil || !strings.Contains(err.Error(), "git rev-parse") {
		t.Errorf("Evidence outside repo = %v", err)
	}
	project := repo(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Ensure(cancelled, project, filepath.Join(t.TempDir(), "ws"), "", ""); err == nil {
		t.Error("Ensure ignored cancellation")
	}
}

func TestEvidenceLimit(t *testing.T) {
	ctx := context.Background()
	project := repo(t)
	artifacts := t.TempDir()
	w := New()
	base := gitIn(t, project, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(project, "big.txt"), bytes.Repeat([]byte("x\n"), maxEvidence), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := w.Evidence(ctx, project, project, artifacts, base)
	if err == nil || !strings.Contains(err.Error(), "capture limit") {
		t.Errorf("oversized evidence = %v", err)
	}
}

// Git says that the disk is full in one way for its index and in another for
// its objects.
func TestEvidenceReportsAFullDisk(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, command, message string
		want                   bool
	}{
		{"index", "read-tree", "fatal: sha1 file 'index.lock' write error. Out of diskspace", true},
		{"object", "add", "fatal: unable to write loose object file: No space left on device", true},
		{"another failure", "add", "fatal: unable to write loose object file: Permission denied", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, artifacts, bin := repo(t), t.TempDir(), t.TempDir()
			base := gitIn(t, project, "rev-parse", "HEAD")
			// run passes "-c core.hooksPath=..." before the command.
			script := fmt.Sprintf("#!/bin/sh\nif [ \"$3\" = %s ]; then echo %q >&2; exit 128; fi\nexec '%s' \"$@\"\n", tt.command, tt.message, realGit)
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := New().Evidence(t.Context(), project, project, artifacts, base)
			if err == nil || !strings.Contains(err.Error(), tt.message) || errors.Is(err, syscall.ENOSPC) != tt.want {
				t.Fatalf("evidence error = %v, want a full disk: %v", err, tt.want)
			}
		})
	}
}

// A binary file too large for a patch is named by its content, so each version
// of it still gives other evidence.
func TestEvidenceOfALargeBinaryFile(t *testing.T) {
	project, artifacts, w := repo(t), t.TempDir(), New()
	base := gitIn(t, project, "rev-parse", "HEAD")
	evidence := func(seed byte) string {
		video := make([]byte, maxEvidence+1<<20)
		_, _ = rand.NewChaCha8([32]byte{seed}).Read(video) // it does not compress
		if err := os.WriteFile(filepath.Join(project, "video.mp4"), video, 0o600); err != nil {
			t.Fatal(err)
		}
		diff, err := w.Evidence(t.Context(), project, project, artifacts, base)
		if err != nil {
			t.Fatal(err)
		}
		return string(diff)
	}
	first, second := evidence(1), evidence(2)
	if first == second {
		t.Error("two contents gave the same evidence")
	}
	if first != evidence(1) {
		t.Error("the same content gave other evidence")
	}
	if !strings.Contains(first, "video.mp4 differ") || len(first) > 1<<10 {
		t.Errorf("evidence = %.300s", first)
	}
}

// filterRepo returns a project whose own configuration runs script on every
// file that git writes to a checkout.
func filterRepo(t *testing.T, script string) string {
	t.Helper()
	project := repo(t)
	path := filepath.Join(t.TempDir(), "filter")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, project, "config", "filter.test.smudge", path)
	write(t, filepath.Join(project, ".git", "info"), "attributes", "* filter=test\n")
	return project
}

func TestProgramsDoNotSeeNonAllowlistedEnvironment(t *testing.T) {
	t.Setenv("GOWORKER_TEST_SECRET", "hunter2")
	t.Setenv("GIT_AUTHOR_NAME", "ambient")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	out := filepath.Join(t.TempDir(), "env")
	project := filterRepo(t, "env > '"+out+"'\ncat\n")
	if _, err := New().Ensure(context.Background(), project, filepath.Join(t.TempDir(), "ws"), "", ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the project's filter did not run: %v", err)
	}
	env := string(data)
	if !strings.Contains(env, "PATH=") {
		t.Errorf("filter lost allowlisted PATH:\n%s", env)
	}
	for _, leaked := range []string{"GOWORKER_TEST_SECRET", "hunter2", "GIT_AUTHOR_NAME=ambient"} {
		if strings.Contains(env, leaked) {
			t.Errorf("filter environment contains %q:\n%s", leaked, env)
		}
	}
}

func TestRunKillsProcessGroupOnCancel(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The filter leaves a background child in git's process group that ignores SIGTERM.
	project := filterRepo(t, "trap '' TERM\n(trap '' TERM; echo $$ > '"+pidFile+"'; sleep 60) &\nsleep 60\n")
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	path := filepath.Join(t.TempDir(), "ws")
	_, err := New().Ensure(ctx, project, path, "", "")
	if err == nil {
		t.Fatal("Ensure succeeded despite the hanging filter")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("Ensure took %s to stop", elapsed)
	}
	if !missing(path) {
		t.Error("an incomplete workspace looks ready")
	}
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Skipf("filter child did not start: %v", readErr)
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
	t.Errorf("background filter process %d survived cancellation", pid)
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
	base := gitIn(t, project, "rev-parse", "HEAD")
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
	got, err := w.Evidence(ctx, project, project, artifacts, base)
	if err != nil {
		t.Fatal(err)
	}
	// Index abbreviations depend on object IDs, so blank them before comparing.
	normalized := regexp.MustCompile(`(?m)^index [0-9a-f]+\.\.[0-9a-f]+`).ReplaceAllString(string(got), "index X..Y")
	if normalized != preserveGolden {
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
	_, commit, err := New().Deliver(ctx, project, project, artifacts, base, "goworker/t_0001", message)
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
	paths, err := New().ChangedPaths(t.Context(), path, path, artifacts, base)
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
		if _, err := New().ChangedPaths(t.Context(), path, path, artifacts, base); err == nil || !strings.Contains(err.Error(), "ignored files") {
			t.Fatalf("ignored %s did not prevent an incomplete inventory: %v", name, err)
		}
		if err := os.Remove(filepath.Join(path, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("edited.go", filepath.Join(path, "link.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := New().ChangedPaths(t.Context(), path, path, artifacts, base); err == nil {
		t.Fatal("accepted a symlink named like a Go source file")
	}
}

func TestEvidenceIgnoresProjectDiffSettings(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, key, value string }{
		{"no prefix", "diff.noprefix", "true"},
		{"mnemonic prefix", "diff.mnemonicPrefix", "true"},
		{"source prefix", "diff.srcPrefix", "x/"},
		{"color always", "color.ui", "always"},
		{"no renames", "diff.renames", "false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := repo(t)
			gitIn(t, project, "config", tt.key, tt.value)
			write(t, project, "old.txt", "moved\n")
			gitIn(t, project, "add", ".")
			gitIn(t, project, "commit", "-q", "-m", "more")
			base := gitIn(t, project, "rev-parse", "HEAD")
			write(t, project, "a.txt", "two\n")
			if err := os.Rename(filepath.Join(project, "old.txt"), filepath.Join(project, "new.txt")); err != nil {
				t.Fatal(err)
			}
			got, err := New().Evidence(t.Context(), project, project, t.TempDir(), base)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(got), "diff --git a/a.txt b/a.txt\n") || !strings.Contains(string(got), "\n--- a/a.txt\n+++ b/a.txt\n") || strings.Contains(string(got), "\x1b") ||
				!strings.Contains(string(got), "\nrename from old.txt\nrename to new.txt\n") {
				t.Errorf("evidence follows the project's setting:\n%q", got)
			}
		})
	}
}

func TestChangesOfShape(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// setup changes the project before base; edit changes the workspace after it.
		setup, edit func(t *testing.T, dir string)
		want        []string
	}{
		{name: "file replaced by a folder and the other way round",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "d", "file\n")
				if err := os.Mkdir(filepath.Join(dir, "e"), 0o700); err != nil {
					t.Fatal(err)
				}
				write(t, dir, "e/f", "x\n")
			},
			edit: func(t *testing.T, dir string) {
				for _, name := range []string{"d", "e"} {
					if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
					t.Fatal(err)
				}
				write(t, dir, "d/g", "y\n")
				write(t, dir, "e", "now a file\n")
			},
			want: []string{"d", "d/g", "e", "e/f"}},
		{name: "files with CRLF under core.autocrlf",
			setup: func(t *testing.T, dir string) {
				gitIn(t, dir, "config", "core.autocrlf", "true")
				write(t, dir, "w.txt", "a\r\nb\r\n")
			},
			edit: func(t *testing.T, dir string) {
				gitIn(t, dir, "config", "core.autocrlf", "true")
				write(t, dir, "w.txt", "a\r\nb\r\n")
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			project := repo(t)
			tt.setup(t, project)
			gitIn(t, project, "add", ".")
			gitIn(t, project, "commit", "-q", "-m", "setup")
			path := filepath.Join(t.TempDir(), "ws")
			w := New()
			if _, err := w.Ensure(ctx, project, path, "", ""); err != nil {
				t.Fatal(err)
			}
			tt.edit(t, path)
			artifacts := t.TempDir()
			base, err := w.Base(ctx, project, path, artifacts)
			if err != nil {
				t.Fatal(err)
			}
			got, err := w.ChangedPaths(ctx, project, path, artifacts, base)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("ChangedPaths = %v, %v, want %v", got, err, tt.want)
			}
			_, _, err = w.Deliver(ctx, project, path, artifacts, base, "goworker/shape", "shape")
			if (err == nil) != (len(tt.want) > 0) {
				t.Errorf("Deliver = %v with %d changed paths", err, len(tt.want))
			}
		})
	}
}

func TestEnsureExplainsAProjectItCannotStartFrom(t *testing.T) {
	t.Parallel()
	good := repo(t)
	empty := t.TempDir()
	gitIn(t, empty, "init", "-q")
	broken := repo(t)
	write(t, broken, ".git/config", "[broken\n")
	locked := repo(t)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	for _, tt := range []struct{ name, project, branch, commit, want string }{
		{"folder that cannot be read", locked, "", "", "the daemon is not allowed to read the project folder: "},
		{"another failure of git keeps its reason", broken, "", "", "git symbolic-ref: "},
		{"moved folder", filepath.Join(t.TempDir(), "gone"), "", "", "the project folder is not there: "},
		{"no repository", t.TempDir(), "", "", "the project folder is not a Git repository: "},
		{"no repository with a base branch", t.TempDir(), "main", "", "the project folder is not a Git repository: "},
		{"no commit", empty, "", "", "the project has no commit yet"},
		{"branch renamed", good, "renamed", "", "the project has no branch renamed"},
		{"commit that is gone", good, "", strings.Repeat("a", 40), "git "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.project == locked && os.Geteuid() == 0 {
				t.Skip("root can read every folder")
			}
			_, err := New().Ensure(t.Context(), tt.project, filepath.Join(t.TempDir(), "w"), tt.branch, tt.commit)
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Fatalf("Ensure = %v, want %q", err, tt.want)
			}
		})
	}
	// A task that already has its workspace needs the project too.
	if _, err := New().Ensure(t.Context(), filepath.Join(t.TempDir(), "gone"), t.TempDir(), "", ""); err == nil || !strings.Contains(err.Error(), "is not there") {
		t.Fatalf("existing workspace: %v", err)
	}
}

func TestGitInAMissingFolderNamesTheFolder(t *testing.T) {
	t.Parallel()
	gone := filepath.Join(t.TempDir(), "gone")
	if _, err := run(t.Context(), gone, nil, "status"); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), gone) || strings.Contains(err.Error(), "fork/exec") {
		t.Fatalf("run = %v, want it to name %s", err, gone)
	}
}
