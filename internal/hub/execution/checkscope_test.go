package execution_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type scopeTestWorkspace struct {
	hubtest.StubWorkspace
	paths []string
	err   error
}

func (w scopeTestWorkspace) ChangedPaths(context.Context, string, string, string, string) ([]string, error) {
	return w.paths, w.err
}

func (scopeTestWorkspace) Ensure(_ context.Context, _, root, _, _ string) (string, error) {
	files := map[string]string{
		"go.mod":                         "module github.com/NNull13/GoWorkerAI/v2\n\ngo 1.27.0\n\ntoolchain go1.27.5\n",
		"root_test.go":                   "package root\nimport \"testing\"\nfunc TestRoot(*testing.T) {}\n",
		"root.go":                        "package root\n",
		"internal/agents/agents.go":      "package agents\n",
		"internal/agents/agents_test.go": "package agents_test\nimport (\n\"testing\"\n_ \"github.com/NNull13/GoWorkerAI/v2/helper\"\n)\nfunc TestOne(*testing.T) {}\n",
		"helper/helper.go":               "package helper\n",
		"internal/agents/race_test.go":   "//go:build race\n\npackage agents_test\nimport _ \"github.com/NNull13/GoWorkerAI/v2/racehelper\"\n",
		"racehelper/helper.go":           "package racehelper\n",
		"internal/hub/hub.go":            "package hub\n",
	}
	for name, data := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			return "", err
		}
	}
	return "", nil
}

func TestClassifyCheck(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, "workspace")
	if _, err := (scopeTestWorkspace{}).Ensure(t.Context(), "", root, "", ""); err != nil {
		t.Fatal(err)
	}
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"go", "test", "./..."}
	const agentFail = "--- FAIL: TestOne (0.00s)\nFAIL github.com/NNull13/GoWorkerAI/v2/internal/agents 0.01s\n"
	const rootFail = "--- FAIL: TestRoot (0.00s)\nFAIL github.com/NNull13/GoWorkerAI/v2 0.01s\n"
	for _, tt := range []struct {
		name, output, want string
		touches, paths     []string
		err                error
	}{
		{"unrelated", agentFail, checks.ScopeOut, []string{"internal/hub/"}, []string{"internal/hub/hub.go"}, nil},
		{"test-only local dependency", agentFail, checks.ScopeIn, []string{"internal/hub/"}, []string{"helper/helper.go"}, nil},
		{"mixed including root", agentFail + rootFail, checks.ScopeIn, []string{"root.go"}, nil, nil},
		{"root can read subdirectory", rootFail, checks.ScopeUnknown, []string{"internal/"}, []string{"internal/hub/hub.go"}, nil},
		{"declared directory", agentFail, checks.ScopeIn, []string{"internal/"}, nil, nil},
		{"component boundary", agentFail, checks.ScopeOut, []string{"internal/agents2/"}, nil, nil},
		{"metadata", agentFail, checks.ScopeUnknown, []string{"internal/hub/"}, []string{"go.work.sum"}, nil},
		{"declared module file", agentFail, checks.ScopeUnknown, []string{"go.mod"}, nil, nil},
		{"declared test data file", agentFail, checks.ScopeUnknown, []string{"internal/agents/testdata/case.json"}, nil, nil},
		{"declared test data directory", agentFail, checks.ScopeUnknown, []string{"internal/agents/testdata/"}, nil, nil},
		{"non-Go file outside every package", agentFail, checks.ScopeOut, []string{"desktop/frontend/app/view.js"}, nil, nil},
		{"non-Go directory outside every package", agentFail, checks.ScopeOut, []string{"desktop/frontend/"}, []string{"desktop/frontend/app/view.js"}, nil},
		{"workflow file", agentFail, checks.ScopeOut, []string{".github/workflows/go.yml"}, nil, nil},
		{"only non-Go touches and changes", agentFail, checks.ScopeOut, []string{"docs/", "README.md"}, []string{"docs/API.md", "Makefile"}, nil},
		{"non-Go file in the root package", rootFail, checks.ScopeIn, []string{"README.md"}, nil, nil},
		{"non-Go file beside a package", agentFail, checks.ScopeIn, []string{"internal/agents/notes.md"}, nil, nil},
		{"non-Go touch with a Go touch in a package", agentFail, checks.ScopeIn, []string{"desktop/frontend/", "internal/agents/agents.go"}, nil, nil},
		{"non-Go touch with a Go touch elsewhere", agentFail, checks.ScopeOut, []string{"desktop/frontend/", "internal/hub/hub.go"}, nil, nil},
		{"non-Go change beside a package", agentFail, checks.ScopeIn, []string{"desktop/frontend/"}, []string{"internal/agents/notes.md"}, nil},
		{"vendor", agentFail, checks.ScopeUnknown, []string{"internal/hub/"}, []string{"vendor/example/source.go"}, nil},
		{"missing metadata", strings.ReplaceAll(agentFail, "/agents", "/missing"), checks.ScopeUnknown, []string{"internal/hub/"}, nil, nil},
		{"workspace error", agentFail, checks.ScopeUnknown, []string{"internal/hub/"}, nil, errors.New("workspace unavailable")},
		{"undeclared", agentFail, checks.ScopeUnknown, nil, nil, nil},
		{"truncated", agentFail + "\n[log truncated]\n", checks.ScopeUnknown, []string{"internal/hub/"}, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			failed := execution.CheckError{ExitCode: 1}
			failed.Log = "check.log"
			failed.Output = "excerpt without tests"
			log := fmt.Sprintf("adapter: command\nargv: %q\nprompt: 0 bytes\n---\n%s\n---\nstatus: exit status 1\n", append([]string{goPath}, argv[1:]...), tt.output)
			if err := os.WriteFile(filepath.Join(state, failed.Log), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			h := hub.New(hub.Deps{StateDir: state, Workspace: scopeTestWorkspace{paths: tt.paths, err: tt.err}})
			if err := h.ClassifyCheck(t.Context(), &failed, workflows.Command{Argv: argv}, tt.touches, evidence.Worktree{Workspaces: h.Deliverer.Workspaces, Path: root}, true); err != nil || failed.ScopeResult != tt.want {
				t.Fatalf("classification = %+v, %v, want %s", failed, err, tt.want)
			}
			if want := tt.name != "truncated"; failed.Parsed != want || (len(failed.Failures) != 0) != want {
				t.Fatalf("parsed = %v, diagnostics = %+v, want diagnostics %t", failed.Parsed, failed.Failures, want)
			}
		})
	}
	failed := execution.CheckError{Output: agentFail, ExitCode: 1}
	h := hub.New(hub.Deps{StateDir: state, Workspace: scopeTestWorkspace{}})
	if err := h.ClassifyCheck(t.Context(), &failed, workflows.Command{Argv: argv}, []string{"internal/hub/"}, evidence.Worktree{Workspaces: h.Deliverer.Workspaces, Path: root}, true); err != nil || failed.ScopeResult != checks.ScopeUnknown || len(failed.Failures) != 0 {
		t.Fatalf("unreadable log classified as %+v, %v", failed, err)
	}
}

func TestCheckScopeProcessErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := execution.ScopeProcessError(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	if err := execution.ScopeProcessError(ctx, process.ErrUncertain); !errors.Is(err, agents.ErrUncertain) {
		t.Fatalf("uncertain termination = %v", err)
	}
}

type replayCheck struct {
	logs  []string
	calls atomic.Int32
}

func (a *replayCheck) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	call := int(a.calls.Add(1))
	if call > len(a.logs) {
		if err := os.WriteFile(step.LogPath, []byte("check passed\n"), 0o600); err != nil {
			return agents.Result{}, err
		}
		return agents.Result{Output: "check passed"}, nil
	}
	if err := os.WriteFile(step.LogPath, []byte(a.logs[call-1]), 0o600); err != nil {
		return agents.Result{}, err
	}
	return agents.Result{ExitCode: 1, Output: "excerpt without test names"}, nil
}

func TestCheckBody(t *testing.T) {
	state := t.TempDir()
	const log = "adapter: command\nargv: [\"check\"]\nprompt: 0 bytes\n---\nprinted\n\n---\nstatus: exit status 1\n"
	if err := os.WriteFile(filepath.Join(state, "check.log"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Deps{StateDir: state})
	if got, want := h.CheckBody("check.log"), "printed\n\n---\nstatus: exit status 1\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	for _, unreadable := range []string{"missing.log", "../check.log", ""} {
		if got := h.CheckBody(unreadable); got != "" {
			t.Errorf("body of %q = %q, want nothing", unreadable, got)
		}
	}
}
