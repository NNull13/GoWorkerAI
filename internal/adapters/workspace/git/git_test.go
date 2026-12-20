package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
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
	if err := w.Ensure(ctx, project, path); err != nil {
		t.Fatal(err)
	}
	if err := w.Ensure(ctx, project, path); err != nil {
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

func TestFailures(t *testing.T) {
	ctx := context.Background()
	w := New()
	notRepo := t.TempDir()
	err := w.Ensure(ctx, notRepo, filepath.Join(t.TempDir(), "ws"))
	if err == nil || !strings.Contains(err.Error(), "git worktree") {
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
	if err := w.Ensure(cancelled, project, filepath.Join(t.TempDir(), "ws")); err == nil {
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
