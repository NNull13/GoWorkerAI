package main

import (
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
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
			argv, detected := cli.DetectCheck(dir)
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
		if got := cli.ProjectID(in); got != want {
			t.Errorf("cli.ProjectID(%q) = %q, want %q", in, got, want)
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
			if err := cli.InitCommand(context.Background(), []string{"--dir", sub}); err != nil {
				t.Fatal(err)
			}
			cfg, err := manifest.Load(filepath.Join(root, cli.DefaultManifestName), manifestAdapters())
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Workflows) != 3 || cfg.Projects[cli.ProjectID(root)].Root != root {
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
	path := filepath.Join(root, cli.DefaultManifestName)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cli.InitCommand(context.Background(), []string{"--dir", root})
	var ee cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 2 {
		t.Fatalf("err = %v, want usage error", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine" {
		t.Fatalf("manifest was overwritten: %q", got)
	}
	if err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte("apiVersion")) {
		t.Fatalf("--force did not rewrite: %q", got)
	}
}

func TestInitRejectsNonRepoAndExtraArgs(t *testing.T) {
	for _, args := range [][]string{{"--dir", t.TempDir()}, {"extra"}, {"--bogus"}} {
		var ee cli.ExitError
		if err := cli.InitCommand(context.Background(), args); !errors.As(err, &ee) || ee.Code != 2 {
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
		if _, err := manifest.Load(f, manifestAdapters()); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestPrintDecisionHints(t *testing.T) {
	for _, tc := range []struct {
		name    string
		globals string
		want    []string
	}{
		{"default daemon", "", []string{"goworker approve a_1 --hash abc123", `goworker reject a_1 --reason "..."`}},
		{"explicit state dir", "--state-dir /s/dir ", []string{
			"goworker --state-dir /s/dir approve a_1 --hash abc123",
			`goworker --state-dir /s/dir reject a_1 --reason "..."`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cli.PrintDecisionHints(&buf, client.Approval{ID: "a_1", Hash: "abc123"}, tc.globals)
			for _, want := range tc.want {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("hints missing %q: %s", want, buf.String())
				}
			}
		})
	}
}

func TestGlobalArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"not passed", nil, ""},
		{"plain", []string{"--state-dir", "/var/gw"}, "--state-dir /var/gw "},
		{"spaces and quote", []string{"--state-dir", "/a b/it's"}, `--state-dir '/a b/it'\''s' `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := flag.NewFlagSet("goworker", flag.ContinueOnError)
			flags.String("state-dir", "", "")
			if err := flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			state := "/default"
			if len(tc.args) == 2 {
				state = tc.args[1]
			}
			if got := globalArgs(flags, state); got != tc.want {
				t.Fatalf("globalArgs = %q, want %q", got, tc.want)
			}
		})
	}
}
