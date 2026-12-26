// Package checks reads what the check of a project printed: which Go tests failed,
// whether a change can be the cause, and the lines worth keeping.
package checks

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Adapter names the agent that runs a project check command.
const Adapter = "command"

var (
	packageName    = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_./+-]*$`)
	testFailure    = regexp.MustCompile(`^\s*--- FAIL: (\S+) \(\d+(\.\d+)?s\)$`)
	packageFailure = regexp.MustCompile(`^FAIL\s+(\S+)\s+\d+(\.\d+)?s$`)
	packagePass    = regexp.MustCompile(`^(ok|\?) *\t(\S+)(\s|$)`)
)

// Command is a check that runs `go test`.
type Command struct {
	// Packages selects what it tests, as the arguments say.
	Packages []string
	// JSON and Race report the flags -json and -race.
	JSON, Race bool
}

// ParseCommand reads the arguments of a check. ok is false when it is not a
// `go test` whose packages and dependencies the arguments alone tell; JSON is
// right even then.
func ParseCommand(argv []string) (command Command, ok bool) {
	if len(argv) < 2 || filepath.Base(argv[0]) != "go" || argv[1] != "test" {
		return Command{}, false
	}
	for _, arg := range argv[2:] {
		switch arg {
		case "-json":
			command.JSON = true
		case "-race":
			command.Race = true
		case "-count=1", "-trimpath":
			// They change neither the selected packages nor their dependencies.
		default:
			name := strings.TrimPrefix(arg, "./")
			if arg != "." && name != "..." &&
				(strings.HasSuffix(name, ".go") || !packageName.MatchString(name) || path.Clean(name) != name || strings.Contains(strings.TrimSuffix(name, "/..."), "...")) {
				return Command{JSON: command.JSON, Race: command.Race}, false
			}
			command.Packages = append(command.Packages, arg)
		}
	}
	return command, true
}

// packageResult is what the output says about one package.
type packageResult struct {
	tests       map[string]bool
	terminal    string
	started     bool
	testActions map[string]string
}

// findings collects the results of a run. unknown says that the output holds
// something that does not fit, so the failures may not be all.
type findings struct {
	packages map[string]*packageResult
	unknown  bool
}

func (f *findings) record(pkg string) *packageResult {
	if !packageName.MatchString(pkg) {
		f.unknown = true
		return nil
	}
	if f.packages[pkg] == nil {
		f.packages[pkg] = &packageResult{tests: make(map[string]bool)}
	}
	return f.packages[pkg]
}

func (f *findings) add(pkg, test, action string) {
	record := f.record(pkg)
	if record == nil {
		return
	}
	if record.terminal != "" {
		f.unknown = true
	}
	if test == "" {
		record.terminal = action
	} else if action == "fail" {
		record.tests[test] = true
	}
}

func (f *findings) jsonAction(pkg, test, action string) {
	switch action {
	case "start":
		if record := f.record(pkg); record != nil {
			f.unknown = f.unknown || record.started || record.terminal != ""
			record.started = true
		}
	case "fail", "pass", "skip":
		f.add(pkg, test, action)
		if record := f.packages[pkg]; record != nil && test != "" {
			if record.testActions == nil {
				record.testActions = make(map[string]string)
			}
			if prior := record.testActions[test]; prior != "" && prior != action {
				f.unknown = true
			}
			record.testActions[test] = action
		}
	case "run", "pause", "cont", "output", "bench":
	default:
		f.unknown = true
	}
}

func crashed(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") ||
		strings.HasPrefix(line, "signal:") || strings.HasPrefix(line, "go:") ||
		strings.Contains(line, "[log truncated]")
}

// ParseOutput returns the tests that failed, by package. complete is false when
// the output also reports something else, such as a build that failed, or more
// than the failures returned.
func ParseOutput(output string, jsonOutput bool) (failures []workflows.CheckTestFailure, complete bool) {
	found := findings{packages: make(map[string]*packageResult)}
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 4096), process.MaxLine)
	var pending []string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if jsonOutput {
			var event struct{ Action, Package, Test, Output string }
			if err := json.Unmarshal([]byte(line), &event); err != nil || event.Action == "" {
				found.unknown = true
				continue
			}
			if crashed(event.Output) || strings.HasPrefix(event.Action, "build-") {
				found.unknown = true
			}
			found.jsonAction(event.Package, event.Test, event.Action)
			continue
		}
		switch {
		case crashed(line):
			found.unknown = true
			pending = nil
		case testFailure.MatchString(line):
			pending = append(pending, testFailure.FindStringSubmatch(line)[1])
		case packageFailure.MatchString(line):
			pkg := packageFailure.FindStringSubmatch(line)[1]
			for _, test := range pending {
				found.add(pkg, test, "fail")
			}
			found.add(pkg, "", "fail")
			pending = nil
		case line == "FAIL", line == "exit status 1":
			// Go may print a test binary summary before the package summary.
		case strings.HasPrefix(line, "FAIL"), strings.HasPrefix(line, "#"), strings.HasPrefix(strings.TrimSpace(line), "--- FAIL:"):
			found.unknown = true
			pending = nil
		case packagePass.MatchString(line):
			if len(pending) != 0 {
				found.unknown = true
			}
			pending = nil
			found.add(packagePass.FindStringSubmatch(line)[2], "", "pass")
		}
	}
	failures, complete = found.boundedFailures()
	return failures, complete && len(pending) == 0 && scanner.Err() == nil
}

func (f *findings) boundedFailures() ([]workflows.CheckTestFailure, bool) {
	var failures []workflows.CheckTestFailure
	var names int
	for _, pkg := range slices.Sorted(maps.Keys(f.packages)) {
		record := f.packages[pkg]
		if record.started && record.terminal == "" {
			f.unknown = true
		}
		if len(record.tests) == 0 && record.terminal != "fail" {
			continue
		}
		if record.terminal != "fail" || len(record.tests) == 0 {
			f.unknown = true
		}
		if len(failures) == 32 {
			return failures, false
		}
		tests := slices.AppendSeq(make([]string, 0, len(record.tests)), maps.Keys(record.tests))
		slices.Sort(tests)
		if len(tests) > 64-names {
			tests = tests[:64-names]
			f.unknown = true
		}
		failures = append(failures, workflows.CheckTestFailure{Package: pkg, Tests: tests})
		if data, _ := json.Marshal(failures); len(data) > 8<<10 {
			return failures[:len(failures)-1], false
		}
		names += len(tests)
	}
	return failures, !f.unknown && len(failures) > 0
}

type listedPackage struct {
	Dir, ImportPath, ForTest, Name string
	Deps                           []string
	Incomplete, Standard           bool
	Error                          *json.RawMessage
	DepsErrors                     []json.RawMessage
	Module                         *struct {
		Main    bool
		Replace *struct{ Path, Version string }
	}
}

// PackageDirs returns the directories below root of the packages that the failed
// tests depend on. executable is the go command that the check ran.
func PackageDirs(ctx context.Context, executable, root string, command Command, failures []workflows.CheckTestFailure) (map[string]bool, error) {
	const outputLimit = 4 << 20
	out := process.Tail{Max: outputLimit}
	stderr := process.Tail{Max: process.ErrLimit}
	argv := []string{executable, "list", "-deps", "-test",
		"-json=Dir,ImportPath,ForTest,Name,Deps,Incomplete,Standard,Error,DepsErrors,Module", "-buildvcs=false"}
	if command.Race {
		argv = append(argv, "-race")
	}
	argv = append(argv, command.Packages...)
	result, err := process.Run(ctx, process.Spec{
		Argv: argv, Dir: root, Timeout: 10 * time.Second, Stdout: &out, Stderr: &stderr,
		// Allow cached toolchains and checksums without fetching them.
		// GONOPROXY prevents private modules from bypassing GOPROXY.
		Env: []string{"GOPROXY=off", "GONOPROXY=none", "GOSUMDB=sum.golang.org file:///dev/null", "GOTOOLCHAIN=auto"},
	})
	if err != nil {
		return nil, err
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	data := out.String()
	if result.ExitCode() != 0 || stderr.String() != "" || strings.HasPrefix(data, "…") {
		return nil, errors.New("go package listing unavailable")
	}
	return localTestDirs(root, strings.NewReader(data), failures)
}

func localTestDirs(root string, input io.Reader, failures []workflows.CheckTestFailure) (map[string]bool, error) {
	packages := make(map[string]listedPackage)
	decoder := json.NewDecoder(input)
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if pkg.ImportPath == "" || pkg.Dir == "" || pkg.Incomplete || pkg.Error != nil || len(pkg.DepsErrors) > 0 {
			return nil, errors.New("incomplete Go package metadata")
		}
		if _, duplicate := packages[pkg.ImportPath]; duplicate {
			return nil, errors.New("duplicate Go package metadata")
		}
		packages[pkg.ImportPath] = pkg
	}
	wanted := make(map[string]bool)
	failed := make(map[string]bool)
	for _, failure := range failures {
		pkg, ok := packages[failure.Package]
		testMain := packages[failure.Package+".test"]
		if !ok || pkg.ForTest != "" || testMain.Name != "main" || testMain.Dir != pkg.Dir {
			return nil, errors.New("failed Go package missing from listing")
		}
		failed[failure.Package] = true
		wanted[pkg.ImportPath] = true
		for _, dep := range pkg.Deps {
			wanted[dep] = true
		}
	}
	for _, pkg := range packages {
		original, testMain := strings.CutSuffix(pkg.ImportPath, ".test")
		if failed[pkg.ForTest] || testMain && failed[original] {
			wanted[pkg.ImportPath] = true
			for _, dep := range pkg.Deps {
				wanted[dep] = true
			}
		}
	}
	dirs := make(map[string]bool)
	for id := range wanted {
		pkg, ok := packages[id]
		if !ok || !filepath.IsAbs(pkg.Dir) {
			return nil, errors.New("missing Go dependency")
		}
		rel, err := filepath.Rel(root, pkg.Dir)
		if err != nil {
			return nil, err
		}
		if !filepath.IsLocal(rel) {
			if failed[id] || !pkg.Standard && (pkg.Module == nil || pkg.Module.Main ||
				pkg.Module.Replace != nil && pkg.Module.Replace.Version == "") {
				return nil, errors.New("go dependency outside workspace")
			}
			continue
		}
		resolved, err := filepath.EvalSymlinks(pkg.Dir)
		if err != nil || resolved != pkg.Dir {
			return nil, errors.New("unresolved Go package directory")
		}
		dirs[filepath.ToSlash(rel)] = true
	}
	return dirs, nil
}
