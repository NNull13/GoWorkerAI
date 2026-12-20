package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/config"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
)

func gitRepo(t *testing.T, files ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDetectCheck(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    []string
		want     string
		detected bool
	}{
		{"go", []string{"go.mod"}, "go test ./...", true},
		{"node", []string{"package.json"}, "npm test", true},
		{"pyproject", []string{"pyproject.toml"}, "pytest", true},
		{"pytest.ini", []string{"pytest.ini"}, "pytest", true},
		{"cargo", []string{"Cargo.toml"}, "cargo test", true},
		{"go wins", []string{"package.json", "go.mod"}, "go test ./...", true},
		{"unknown", nil, "sh", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			argv, detected := detectCheck(dir)
			if detected != tc.detected || !strings.HasPrefix(strings.Join(argv, " "), tc.want) {
				t.Fatalf("detectCheck = %v, %v", argv, detected)
			}
		})
	}
}

func TestProjectID(t *testing.T) {
	for in, want := range map[string]string{
		"/work/my repo": "my-repo", "/work/api": "api", "/work/_x_": "x", "/": "project", "/w/001": "project-001", "/w/Yes": "project-Yes",
	} {
		if got := projectID(in); got != want {
			t.Errorf("projectID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInitWritesValidManifest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
	}{{"go", []string{"go.mod"}}, {"placeholder", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			root := gitRepo(t, tc.files...)
			sub := filepath.Join(root, "pkg")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := initCommand(context.Background(), []string{"--dir", sub}); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(filepath.Join(root, defaultManifestName), daemon.Adapters())
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Workflows) != 3 || cfg.Projects[projectID(root)].Root != root {
				t.Fatalf("unexpected config: %+v", cfg)
			}
			for _, name := range []string{"fix-issue", "write-tests", "review-only"} {
				if _, ok := cfg.Workflows[name]; !ok {
					t.Errorf("missing workflow %s", name)
				}
			}
		})
	}
}

func TestInitDoesNotOverwriteWithoutForce(t *testing.T) {
	root := gitRepo(t)
	path := filepath.Join(root, defaultManifestName)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := initCommand(context.Background(), []string{"--dir", root})
	var ee exitError
	if !errors.As(err, &ee) || ee.code != 2 {
		t.Fatalf("err = %v, want usage error", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine" {
		t.Fatalf("manifest was overwritten: %q", got)
	}
	if err := initCommand(context.Background(), []string{"--dir", root, "--force"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte("apiVersion")) {
		t.Fatalf("--force did not rewrite: %q", got)
	}
}

func TestInitRejectsNonRepoAndExtraArgs(t *testing.T) {
	for _, args := range [][]string{{"--dir", t.TempDir()}, {"extra"}, {"--bogus"}} {
		var ee exitError
		if err := initCommand(context.Background(), args); !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("args %v: err = %v, want exit 2", args, err)
		}
	}
}

func TestExamplesValidate(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "*.yaml"))
	if err != nil || len(files) != 3 {
		t.Fatalf("examples = %v, %v", files, err)
	}
	for _, f := range files {
		if _, err := config.Load(f, daemon.Adapters()); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestPrintDecisionHints(t *testing.T) {
	var buf bytes.Buffer
	printDecisionHints(&buf, client.Approval{ID: "a_1", Hash: "abc123"}, "")
	for _, want := range []string{"goworker approve a_1 --hash abc123", `goworker reject a_1 --reason "..."`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("hints missing %q: %s", want, buf.String())
		}
	}
}

func TestApplyExpectCurrent(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := initCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(repo, defaultManifestName)
	state, err := os.MkdirTemp("/tmp", "gws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(ctx, state) }()
	t.Cleanup(func() { cancel(); <-done })
	c := client.New(daemon.SocketPath(state))
	defer c.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(daemon.SocketPath(state)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if id, err := currentRevision(ctx, c); err != nil || id != "none" {
		t.Fatalf("currentRevision with no config = %q, %v", id, err)
	}
	apply := []string{"config", "apply", manifest, "--expect", "current"}
	if err := configCommand(ctx, c, apply[1:]); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	first, err := c.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := currentRevision(ctx, c); err != nil || id != first.ID {
		t.Fatalf("currentRevision = %q, %v; want %q", id, err, first.ID)
	}
	// A stale explicit revision still conflicts: compare-and-set is unchanged.
	err = configCommand(ctx, c, []string{"apply", manifest, "--expect", "rev_stale"})
	var api *client.APIError
	if !errors.As(err, &api) || api.Code != "REVISION_CONFLICT" {
		t.Fatalf("stale expect err = %v, want REVISION_CONFLICT", err)
	}
}
