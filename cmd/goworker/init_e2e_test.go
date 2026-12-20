package main

import (
	"context"
	"errors"
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// initAndLoad runs init in root and loads the manifest it wrote.
func initAndLoad(t *testing.T, root string) workflows.Catalog {
	t.Helper()
	if err := cli.InitCommand(context.Background(), []string{"--dir", root}); err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := manifest.Load(filepath.Join(root, cli.DefaultManifestName), manifestAdapters())
	if err != nil {
		t.Fatalf("generated manifest does not validate: %v", err)
	}
	return cfg
}

func TestInitDetectsEcosystems(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"node", []string{"package.json"}, []string{"npm", "test"}},
		{"python pyproject", []string{"pyproject.toml"}, []string{"pytest"}},
		{"python pytest.ini", []string{"pytest.ini"}, []string{"pytest"}},
		{"rust", []string{"Cargo.toml"}, []string{"cargo", "test"}},
		{"go", []string{"go.mod"}, []string{"go", "test", "./..."}},
		{"placeholder", nil, cli.CheckPlaceholder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := gitRepo(t, tc.files...)
			cfg := initAndLoad(t, root)
			got := cfg.Projects[cli.ProjectID(root)].Check.Argv
			if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
				t.Fatalf("check argv = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInitHostileDirectoryNames(t *testing.T) {
	for _, name := range []string{
		"my project", `it's "quoted"`, "a:b", "naïve-プロジェクト", "yes", "No", "null", "123", "~", "true", "#x", "- a", "{a}", "key: value",
	} {
		t.Run(name, func(t *testing.T) {
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(parent, name)
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Skipf("filesystem rejects %q: %v", name, err)
			}
			if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			cfg := initAndLoad(t, root)
			id := cli.ProjectID(root)
			project, ok := cfg.Projects[id]
			if !ok || len(cfg.Projects) != 1 {
				t.Fatalf("projects = %v, want only %q", cfg.Projects, id)
			}
			if project.Root != root {
				t.Fatalf("root = %q, want %q", project.Root, root)
			}
			for wf, w := range cfg.Workflows {
				if len(w.Projects) != 1 || w.Projects[0] != id {
					t.Errorf("workflow %s projects = %v, want [%s]", wf, w.Projects, id)
				}
			}
		})
	}
}

func TestInitManifestMode(t *testing.T) {
	root := gitRepo(t)
	initAndLoad(t, root)
	info, err := os.Stat(filepath.Join(root, cli.DefaultManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644&^currentUmask(t) {
		t.Fatalf("mode = %v, want 0644 under the process umask", got)
	}
}

// currentUmask reads the process umask without leaving it changed.
func currentUmask(t *testing.T) os.FileMode {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o777)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	info, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	return 0o777 &^ info.Mode().Perm()
}

func TestInitForceReplacesAtomically(t *testing.T) {
	root := gitRepo(t)
	path := filepath.Join(root, cli.DefaultManifestName)
	if err := os.WriteFile(path, []byte("mine"), 0o640); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("--force rewrote the file in place; want a rename of a new file")
	}
	if after.Mode().Perm() != before.Mode().Perm() {
		t.Errorf("mode = %v, want preserved %v", after.Mode().Perm(), before.Mode().Perm())
	}
	if _, err := manifest.Load(path, manifestAdapters()); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "."+cli.DefaultManifestName) {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestInitForceRefusesSymlinkAndNonRegular(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, path string) (guard string)
	}{
		{"symlink to file", func(t *testing.T, path string) string {
			target := filepath.Join(t.TempDir(), "elsewhere.yaml")
			if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		}},
		{"dangling symlink", func(t *testing.T, path string) string {
			target := filepath.Join(t.TempDir(), "missing.yaml")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		}},
		{"directory", func(t *testing.T, path string) string {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := gitRepo(t)
			path := filepath.Join(root, cli.DefaultManifestName)
			guard := tc.setup(t, path)
			err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"})
			var ee cli.ExitError
			if !errors.As(err, &ee) || ee.Code != 2 {
				t.Fatalf("err = %v, want usage error", err)
			}
			if got, err := os.ReadFile(guard); guard != "" && err == nil && strings.Contains(string(got), "apiVersion") {
				t.Fatalf("symlink target was written: %q", got)
			}
			if info, err := os.Lstat(path); err != nil || info.Mode().IsRegular() {
				t.Fatalf("path was replaced: %v, %v", info, err)
			}
		})
	}
}

func TestInitWithoutForceKeepsExclusiveCreate(t *testing.T) {
	root := gitRepo(t)
	target := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, cli.DefaultManifestName)); err != nil {
		t.Fatal(err)
	}
	err := cli.InitCommand(context.Background(), []string{"--dir", root})
	var ee cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 2 || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want already exists", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatalf("target changed: %q", got)
	}
}

func TestInitGitDetectionErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	notRepo := t.TempDir()
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		dir  string
		want string
		deny string
	}{
		{"missing directory", missing, "directory " + missing, "not inside a Git repository"},
		{"not a directory", file, "is not a directory", "not inside a Git repository"},
		{"not a repository", notRepo, "not inside a Git repository", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(tc.dir))
			err := cli.InitCommand(context.Background(), []string{"--dir", tc.dir})
			var ee cli.ExitError
			if !errors.As(err, &ee) || ee.Code != 2 {
				t.Fatalf("err = %v, want exit 2", err)
			}
			if !strings.Contains(err.Error(), tc.want) || (tc.deny != "" && strings.Contains(err.Error(), tc.deny)) {
				t.Fatalf("err = %q, want %q without %q", err, tc.want, tc.deny)
			}
		})
	}
}

func TestGitRootIncludesGitStderr(t *testing.T) {
	_, err := cli.GitRoot(context.Background(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("err = %v, want git's own message", err)
	}
}
