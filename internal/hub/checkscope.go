package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	scopeUnknown = "unknown"
	scopeIn      = "in_scope"
	scopeOut     = "out_of_scope"
)

type changedPathWorkspace interface {
	ChangedPaths(ctx context.Context, project, workspace, artifacts, base string) ([]string, error)
}

var (
	packageName    = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_./+-]*$`)
	testFailure    = regexp.MustCompile(`^\s*--- FAIL: (\S+) \(\d+(\.\d+)?s\)$`)
	packageFailure = regexp.MustCompile(`^FAIL\s+(\S+)\s+\d+(\.\d+)?s$`)
	packagePass    = regexp.MustCompile(`^(ok|\?) *\t(\S+)(\s|$)`)
)

func goCheck(argv []string) (selectors []string, jsonOutput, race, supported bool) {
	if len(argv) < 2 || filepath.Base(argv[0]) != "go" || argv[1] != "test" {
		return nil, false, false, false
	}
	for _, arg := range argv[2:] {
		switch arg {
		case "-json":
			jsonOutput = true
		case "-race":
			race = true
		case "-count=1", "-trimpath":
			// They change neither the selected packages nor their dependencies.
		default:
			name := strings.TrimPrefix(arg, "./")
			if arg != "." && name != "..." &&
				(strings.HasSuffix(name, ".go") || !packageName.MatchString(name) || path.Clean(name) != name || strings.Contains(strings.TrimSuffix(name, "/..."), "...")) {
				return nil, jsonOutput, race, false
			}
			selectors = append(selectors, arg)
		}
	}
	return selectors, jsonOutput, race, true
}

type checkPackage struct {
	tests       map[string]bool
	terminal    string
	started     bool
	testActions map[string]string
}

type checkFindings struct {
	packages map[string]*checkPackage
	unknown  bool
}

func (f *checkFindings) record(pkg string) *checkPackage {
	if !packageName.MatchString(pkg) {
		f.unknown = true
		return nil
	}
	if f.packages[pkg] == nil {
		f.packages[pkg] = &checkPackage{tests: make(map[string]bool)}
	}
	return f.packages[pkg]
}

func (f *checkFindings) add(pkg, test, action string) {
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

func (f *checkFindings) jsonAction(pkg, test, action string) {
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

func checkCrash(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") ||
		strings.HasPrefix(line, "signal:") || strings.HasPrefix(line, "go:") ||
		strings.Contains(line, "[log truncated]")
}

func parseCheckOutput(output string, jsonOutput bool) ([]workflows.CheckTestFailure, bool) {
	findings := checkFindings{packages: make(map[string]*checkPackage)}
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
				findings.unknown = true
				continue
			}
			if checkCrash(event.Output) || strings.HasPrefix(event.Action, "build-") {
				findings.unknown = true
			}
			findings.jsonAction(event.Package, event.Test, event.Action)
			continue
		}
		switch {
		case checkCrash(line):
			findings.unknown = true
			pending = nil
		case testFailure.MatchString(line):
			pending = append(pending, testFailure.FindStringSubmatch(line)[1])
		case packageFailure.MatchString(line):
			pkg := packageFailure.FindStringSubmatch(line)[1]
			for _, test := range pending {
				findings.add(pkg, test, "fail")
			}
			findings.add(pkg, "", "fail")
			pending = nil
		case line == "FAIL", line == "exit status 1":
			// Go may print a test binary summary before the package summary.
		case strings.HasPrefix(line, "FAIL"), strings.HasPrefix(line, "#"), strings.HasPrefix(strings.TrimSpace(line), "--- FAIL:"):
			findings.unknown = true
			pending = nil
		case packagePass.MatchString(line):
			if len(pending) != 0 {
				findings.unknown = true
			}
			pending = nil
			findings.add(packagePass.FindStringSubmatch(line)[2], "", "pass")
		}
	}
	failures, complete := findings.boundedFailures()
	return failures, complete && len(pending) == 0 && scanner.Err() == nil
}

func (f *checkFindings) boundedFailures() ([]workflows.CheckTestFailure, bool) {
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

// checkLog returns the log of a check, or nothing when it cannot be read.
func (h *Hub) checkLog(rel string) string {
	filename, err := h.absState(rel)
	if err != nil {
		return ""
	}
	info, err := os.Lstat(filename)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(filename)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, process.DefaultLogLimit+256))
	if err != nil {
		return ""
	}
	return string(data)
}

func (h *Hub) checkOutput(failed *checkFailure, executable string, argv []string) (string, bool) {
	data := h.checkLog(failed.Log)
	header, output, found := strings.Cut(data, "\n---\n")
	want := fmt.Sprintf("adapter: command\nargv: %q\n", append([]string{executable}, argv[1:]...))
	trailer := "\n---\nstatus: exit status " + strconv.Itoa(failed.ExitCode) + "\n"
	body, ended := strings.CutSuffix(output, trailer)
	complete := failed.ExitCode == 1 && found && ended && strings.HasPrefix(header, want) && int64(len(data)-len(trailer)) <= process.DefaultLogLimit
	return body, complete
}

func (h *Hub) classifyCheck(ctx context.Context, failed *checkFailure, project workflows.Project, touches []string, workspace, artifacts, base string, retry bool) error {
	failed.ScopeResult = scopeUnknown
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if failed.lint {
		// Lint output is not go test output: every lint failure is in scope.
		failed.ScopeResult = scopeIn
		return nil
	}
	argv := project.Check.Argv
	if len(argv) == 0 {
		return nil
	}
	selectors, jsonOutput, race, supported := goCheck(argv)
	if !supported && project.Check.Format != workflows.CheckFormatGoTest {
		return nil
	}
	executable, err := exec.LookPath(argv[0])
	if err != nil {
		return nil
	}
	output, full := h.checkOutput(failed, executable, argv)
	if !full {
		return nil
	}
	failures, complete := parseCheckOutput(output, jsonOutput)
	if !complete {
		return nil
	}
	failed.Failures = failures
	failed.parsed = true
	// Wrapper output identifies tests, but cannot establish the build flags,
	// working directories, or other commands that contributed to the exit status.
	if !retry || !supported || len(touches) == 0 || slices.ContainsFunc(touches, unsafeTouch) {
		return nil
	}
	ws, ok := h.ws.(changedPathWorkspace)
	if !ok {
		return nil
	}
	paths, err := ws.ChangedPaths(ctx, project.Root, workspace, artifacts, base)
	if fatal := scopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil || slices.ContainsFunc(paths, unsafeChangedPath) {
		return nil
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil
	}
	dirs, err := checkPackageDirs(ctx, executable, root, selectors, race, failures)
	if fatal := scopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil {
		return nil
	}
	possibleData := false
	for _, name := range slices.Concat(touches, paths) {
		for dir := range dirs {
			if pathInPackage(name, dir) {
				failed.ScopeResult = scopeIn
				return nil
			}
			// Go tests and embedded files can use descendants without
			// importing their directories as packages.
			possibleData = possibleData || dir == "." || strings.HasPrefix(name, dir+"/")
		}
	}
	if !possibleData {
		failed.ScopeResult = scopeOut
	}
	return nil
}

func scopeProcessError(ctx context.Context, err error) error {
	if errors.Is(err, process.ErrUncertain) || errors.Is(err, agents.ErrUncertain) {
		return agents.FromProcess(err)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return context.Cause(ctx)
}

// unsafeChangedPath reports a path whose effect on a Go package cannot be told
// from its name: an unusual path, or a file that configures the whole module.
// Other non-Go files only matter inside a failing package's directory, which
// the package comparison covers.
func unsafeChangedPath(name string) bool {
	return unsafeScopePath(name) || slices.Contains([]string{"go.mod", "go.sum", "go.work", "go.work.sum"}, path.Base(name))
}

func unsafeScopePath(name string) bool {
	return name == "" || path.Clean(name) != name || !filepath.IsLocal(name) ||
		slices.Contains(strings.Split(name, "/"), "vendor")
}

func unsafeTouch(name string) bool {
	if dir, ok := strings.CutSuffix(name, "/"); ok {
		return unsafeScopePath(dir)
	}
	return unsafeChangedPath(name)
}

func pathInPackage(name, dir string) bool {
	prefix := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	// A plain file belongs to its direct package directory. An explicit
	// directory prefix can also cover nested packages.
	if prefix {
		return name == dir || strings.HasPrefix(dir, name+"/")
	}
	return name == dir || path.Dir(name) == dir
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

func checkPackageDirs(ctx context.Context, executable, root string, selectors []string, race bool, failures []workflows.CheckTestFailure) (map[string]bool, error) {
	const outputLimit = 4 << 20
	out := process.Tail{Max: outputLimit}
	stderr := process.Tail{Max: process.ErrLimit}
	argv := []string{executable, "list", "-deps", "-test",
		"-json=Dir,ImportPath,ForTest,Name,Deps,Incomplete,Standard,Error,DepsErrors,Module", "-buildvcs=false"}
	if race {
		argv = append(argv, "-race")
	}
	argv = append(argv, selectors...)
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
