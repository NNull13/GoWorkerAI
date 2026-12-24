package checks

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestParseOutput(t *testing.T) {
	const text = "--- FAIL: TestOne (0.00s)\n    --- FAIL: TestOne/sub (0.00s)\nFAIL\nFAIL\texample.org/one\t0.001s\n" //nolint:dupword // go test prints a binary FAIL line before the package FAIL line
	const jsonTest = `{"Action":"fail","Package":"example.org/one","Test":"TestOne/sub"}` + "\n"
	const jsonPackage = `{"Action":"fail","Package":"example.org/one"}` + "\n"
	for _, tt := range []struct {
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
		t.Run(tt.name, func(t *testing.T) {
			got, complete := ParseOutput(tt.output, tt.json)
			if len(got) != tt.packages || complete != tt.complete {
				t.Fatalf("parse = %+v, %v", got, complete)
			}
			if tt.name == "text" && strings.Join(got[0].Tests, ",") != "TestOne,TestOne/sub" {
				t.Fatalf("tests = %v", got[0].Tests)
			}
			if tt.name == "json" && strings.Join(got[0].Tests, ",") != "TestOne/sub" {
				t.Fatalf("tests = %v", got[0].Tests)
			}
			if strings.HasPrefix(tt.name, "printed failure") && len(got[0].Tests) != 0 {
				t.Fatalf("test leaked across package boundary: %+v", got)
			}
		})
	}
}

func TestParseOutputIsBounded(t *testing.T) {
	var data strings.Builder
	for i := range 33 {
		fmt.Fprintf(&data, "--- FAIL: TestOne (0.00s)\nFAIL example.org/p%02d 0.00s\n", i)
	}
	got, complete := ParseOutput(data.String(), false)
	if complete || len(got) != 32 {
		t.Fatalf("package limit: %d, %v", len(got), complete)
	}
	data.Reset()
	for i := range 65 {
		fmt.Fprintf(&data, "--- FAIL: Test%02d (0.00s)\n", i)
	}
	got, complete = ParseOutput(data.String()+"FAIL example.org/p 0.00s\n", false)
	if complete || len(got) != 1 || len(got[0].Tests) != 64 {
		t.Fatalf("test limit: %+v, %v", got, complete)
	}
	got, complete = ParseOutput("--- FAIL: Test"+strings.Repeat("x", 8192)+" (0.00s)\nFAIL example.org/p 0.00s\n", false)
	if complete || len(got) != 0 {
		t.Fatalf("byte limit: %d, %v", len(got), complete)
	}
}

func TestParseCommand(t *testing.T) {
	for _, tt := range []struct {
		name      string
		argv      []string
		packages  []string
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
			command, supported := ParseCommand(tt.argv)
			if !slices.Equal(command.Packages, tt.packages) || command.Race != tt.race || supported != tt.supported {
				t.Fatalf("command = %+v, supported %t", command, supported)
			}
		})
	}
}

func TestPackageDirsFollowRaceDependencies(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"go.mod":                "module example.org/app\n\ngo 1.27.0\n\ntoolchain go1.27.5\n",
		"agents/agents.go":      "package agents\n",
		"agents/agents_test.go": "package agents_test\nimport \"testing\"\nfunc TestOne(*testing.T) {}\n",
		"agents/race_test.go":   "//go:build race\n\npackage agents_test\nimport _ \"example.org/app/racehelper\"\n",
		"racehelper/helper.go":  "package racehelper\n",
	} {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	failures := []workflows.CheckTestFailure{{Package: "example.org/app/agents", Tests: []string{"TestOne"}}}
	for _, race := range []bool{false, true} {
		dirs, err := PackageDirs(t.Context(), goPath, root, Command{Packages: []string{"./agents"}, Race: race}, failures)
		if err != nil || dirs["racehelper"] != race {
			t.Fatalf("race = %t: directories = %v, %v", race, dirs, err)
		}
	}
}
