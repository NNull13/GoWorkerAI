package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestParseCheckOutput(t *testing.T) {
	const text = "--- FAIL: TestOne (0.00s)\n    --- FAIL: TestOne/sub (0.00s)\nFAIL\nFAIL\texample.org/one\t0.001s\n" //nolint:dupword // go test prints a binary FAIL line before the package FAIL line
	const jsonTest = `{"Action":"fail","Package":"example.org/one","Test":"TestOne/sub"}` + "\n"
	const jsonPackage = `{"Action":"fail","Package":"example.org/one"}` + "\n"
	for _, tc := range []struct {
		name, output   string
		json, complete bool
		packages       int
	}{
		{"text", text + "FAIL\n", false, true, 1},
		{"mixed packages", text + "--- FAIL: TestTwo (0.00s)\nFAIL example.org/two 0.01s\nFAIL\n", false, true, 2},
		{"padded pass and no tests", "ok  \texample.org/pass\t0.001s\n?   \texample.org/empty\t[no test files]\n" + text, false, true, 1},
		{"padded pass after failure", text + "ok  \texample.org/one\t0.001s\n", false, false, 1},
		{"padded skip before failure", "?   \texample.org/one\t[no test files]\n" + text, false, false, 1},
		{"printed failure before pass", "--- FAIL: TestFake (0.00s)\nok  \texample.org/pass\t0.001s\nFAIL example.org/one 0.001s\n", false, false, 1},
		{"printed failure before compiler output", "--- FAIL: TestFake (0.00s)\n# example.org/other\nFAIL example.org/one 0.001s\n", false, false, 1},
		{"printed failure before build failure", "--- FAIL: TestFake (0.00s)\nFAIL example.org/other [build failed]\nFAIL example.org/one 0.001s\n", false, false, 1},
		{"build failure", text + "FAIL example.org/two [build failed]\nFAIL\n", false, false, 1},
		{"package only", text + "FAIL example.org/two 0.01s\n", false, false, 2},
		{"orphan", text + "--- FAIL: TestTwo (0.00s)\nFAIL\n", false, false, 1},
		{"panic", text + "panic: test timed out\n", false, false, 1},
		{"truncated", text + "[log truncated]\n", false, false, 1},
		{"json", jsonTest + jsonTest + jsonPackage, true, true, 1},
		{"json without terminal", jsonTest, true, false, 1},
		{"json package only", jsonPackage, true, false, 1},
		{"json conflicts", jsonTest + jsonPackage + `{"Action":"pass","Package":"example.org/one"}`, true, false, 1},
		{"json build", jsonTest + jsonPackage + `{"Action":"build-fail","ImportPath":"example.org/two"}`, true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, complete := parseCheckOutput(tc.output, tc.json)
			if len(got) != tc.packages || complete != tc.complete {
				t.Fatalf("parse = %+v, %v", got, complete)
			}
			if tc.name == "text" && strings.Join(got[0].Tests, ",") != "TestOne,TestOne/sub" {
				t.Fatalf("tests = %v", got[0].Tests)
			}
			if tc.name == "json" && strings.Join(got[0].Tests, ",") != "TestOne/sub" {
				t.Fatalf("tests = %v", got[0].Tests)
			}
			if strings.HasPrefix(tc.name, "printed failure") && len(got[0].Tests) != 0 {
				t.Fatalf("test leaked across package boundary: %+v", got)
			}
		})
	}
}

func TestCheckScopeBounds(t *testing.T) {
	var data strings.Builder
	for i := range 33 {
		fmt.Fprintf(&data, "--- FAIL: TestOne (0.00s)\nFAIL example.org/p%02d 0.00s\n", i)
	}
	got, complete := parseCheckOutput(data.String(), false)
	if complete || len(got) != 32 {
		t.Fatalf("package limit: %d, %v", len(got), complete)
	}
	data.Reset()
	for i := range 65 {
		fmt.Fprintf(&data, "--- FAIL: Test%02d (0.00s)\n", i)
	}
	got, complete = parseCheckOutput(data.String()+"FAIL example.org/p 0.00s\n", false)
	if complete || len(got) != 1 || len(got[0].Tests) != 64 {
		t.Fatalf("test limit: %+v, %v", got, complete)
	}
	got, complete = parseCheckOutput("--- FAIL: Test"+strings.Repeat("x", 8192)+" (0.00s)\nFAIL example.org/p 0.00s\n", false)
	if complete || len(got) != 0 {
		t.Fatalf("byte limit: %d, %v", len(got), complete)
	}
}

type scopeTestWorkspace struct {
	stubWorkspace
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
	for _, tc := range []struct {
		name, output, want string
		touches, paths     []string
		err                error
	}{
		{"unrelated", agentFail, scopeOut, []string{"internal/hub/"}, []string{"internal/hub/hub.go"}, nil},
		{"test-only local dependency", agentFail, scopeIn, []string{"internal/hub/"}, []string{"helper/helper.go"}, nil},
		{"mixed including root", agentFail + rootFail, scopeIn, []string{"root.go"}, nil, nil},
		{"root can read subdirectory", rootFail, scopeUnknown, []string{"internal/"}, []string{"internal/hub/hub.go"}, nil},
		{"declared directory", agentFail, scopeIn, []string{"internal/"}, nil, nil},
		{"component boundary", agentFail, scopeOut, []string{"internal/agents2/"}, nil, nil},
		{"metadata", agentFail, scopeUnknown, []string{"internal/hub/"}, []string{"go.work.sum"}, nil},
		{"declared module file", agentFail, scopeUnknown, []string{"go.mod"}, nil, nil},
		{"declared test data file", agentFail, scopeUnknown, []string{"internal/agents/testdata/case.json"}, nil, nil},
		{"declared test data directory", agentFail, scopeUnknown, []string{"internal/agents/testdata/"}, nil, nil},
		{"non-Go file outside every package", agentFail, scopeOut, []string{"desktop/frontend/app/view.js"}, nil, nil},
		{"non-Go directory outside every package", agentFail, scopeOut, []string{"desktop/frontend/"}, []string{"desktop/frontend/app/view.js"}, nil},
		{"workflow file", agentFail, scopeOut, []string{".github/workflows/go.yml"}, nil, nil},
		{"only non-Go touches and changes", agentFail, scopeOut, []string{"docs/", "README.md"}, []string{"docs/API.md", "Makefile"}, nil},
		{"non-Go file in the root package", rootFail, scopeIn, []string{"README.md"}, nil, nil},
		{"non-Go file beside a package", agentFail, scopeIn, []string{"internal/agents/notes.md"}, nil, nil},
		{"non-Go touch with a Go touch in a package", agentFail, scopeIn, []string{"desktop/frontend/", "internal/agents/agents.go"}, nil, nil},
		{"non-Go touch with a Go touch elsewhere", agentFail, scopeOut, []string{"desktop/frontend/", "internal/hub/hub.go"}, nil, nil},
		{"non-Go change beside a package", agentFail, scopeIn, []string{"desktop/frontend/"}, []string{"internal/agents/notes.md"}, nil},
		{"vendor", agentFail, scopeUnknown, []string{"internal/hub/"}, []string{"vendor/example/source.go"}, nil},
		{"missing metadata", strings.ReplaceAll(agentFail, "/agents", "/missing"), scopeUnknown, []string{"internal/hub/"}, nil, nil},
		{"workspace error", agentFail, scopeUnknown, []string{"internal/hub/"}, nil, errors.New("workspace unavailable")},
		{"undeclared", agentFail, scopeUnknown, nil, nil, nil},
		{"truncated", agentFail + "\n[log truncated]\n", scopeUnknown, []string{"internal/hub/"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := checkFailure{ExitCode: 1}
			failed.Log = "check.log"
			failed.Output = "excerpt without tests"
			log := fmt.Sprintf("adapter: command\nargv: %q\nprompt: 0 bytes\n---\n%s\n---\nstatus: exit status 1\n", append([]string{goPath}, argv[1:]...), tc.output)
			if err := os.WriteFile(filepath.Join(state, failed.Log), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			h := New(Deps{StateDir: state, Workspace: scopeTestWorkspace{paths: tc.paths, err: tc.err}})
			if err := h.classifyCheck(t.Context(), &failed, workflows.Project{Check: workflows.Command{Argv: argv}}, tc.touches, root, "", "", true); err != nil || failed.ScopeResult != tc.want {
				t.Fatalf("classification = %+v, %v, want %s", failed, err, tc.want)
			}
			if want := tc.name != "truncated"; failed.parsed != want || (len(failed.Failures) != 0) != want {
				t.Fatalf("parsed = %v, diagnostics = %+v, want diagnostics %t", failed.parsed, failed.Failures, want)
			}
		})
	}
	failed := checkFailure{Output: agentFail, ExitCode: 1}
	h := New(Deps{StateDir: state, Workspace: scopeTestWorkspace{}})
	if err := h.classifyCheck(t.Context(), &failed, workflows.Project{Check: workflows.Command{Argv: argv}}, []string{"internal/hub/"}, root, "", "", true); err != nil || failed.ScopeResult != scopeUnknown || len(failed.Failures) != 0 {
		t.Fatalf("unreadable log classified as %+v, %v", failed, err)
	}
}

func TestGoCheck(t *testing.T) {
	for _, tt := range []struct {
		name      string
		argv      []string
		selectors []string
		race      bool
		supported bool
	}{
		{"cached race run", []string{"go", "test", "-race", "-trimpath", "./..."}, []string{"./..."}, true, true},
		{"uncached run", []string{"/usr/local/bin/go", "test", "-count=1", "./internal/hub"}, []string{"./internal/hub"}, false, true},
		{"filtered tests", []string{"go", "test", "-run=TestOne", "./..."}, nil, false, false},
		{"trimpath with a value", []string{"go", "test", "-trimpath=false", "./..."}, nil, false, false},
		{"other command", []string{"go", "vet", "-trimpath", "./..."}, nil, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			selectors, _, race, supported := goCheck(tt.argv)
			if !slices.Equal(selectors, tt.selectors) || race != tt.race || supported != tt.supported {
				t.Fatalf("goCheck = %q, race %t, supported %t", selectors, race, supported)
			}
		})
	}
}

func TestCheckPackageDirsRaceDependency(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (scopeTestWorkspace{}).Ensure(t.Context(), "", root, "", ""); err != nil {
		t.Fatal(err)
	}
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	failures := []workflows.CheckTestFailure{{Package: "github.com/NNull13/GoWorkerAI/v2/internal/agents", Tests: []string{"TestOne"}}}
	for _, race := range []bool{false, true} {
		dirs, err := checkPackageDirs(t.Context(), goPath, root, []string{"./internal/agents"}, race, failures)
		if err != nil || dirs["racehelper"] != race {
			t.Fatalf("race = %t: directories = %v, %v", race, dirs, err)
		}
	}
}

func TestCheckScopeProcessErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := scopeProcessError(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	if err := scopeProcessError(ctx, process.ErrUncertain); !errors.Is(err, agents.ErrUncertain) {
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
