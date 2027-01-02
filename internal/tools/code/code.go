// Package code builds and runs the tools that a person writes: it compiles a
// function once, tries its examples, and calls it for the agents and the workflows.
package code

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

//go:embed harness/main.go.txt
var goHarness []byte

//go:embed harness/runner.py
var pythonHarness []byte

const (
	// buildTimeout leaves time for the first compilation on a small computer.
	buildTimeout = 5 * time.Minute
	// exampleTimeout bounds each run of an example.
	exampleTimeout = 30 * time.Second
	maxLog         = 16 << 10
	// maxBuilt is how many built functions are kept.
	maxBuilt = 60
	// falseKey is the value of every key in a rehearsal.
	falseKey = "rehearsal"
)

// Workshop builds and runs functions. Dir is where it keeps what it compiles.
type Workshop struct {
	Dir     string
	Secrets process.Secrets
	// Cache is where the compiler keeps its work, which is below Dir without it.
	Cache string
	// downloads and archive replace go.dev and what it serves in tests.
	downloads string
	archive   *archive

	mu         sync.Mutex
	found      map[string]program
	installing bool
	// building lets one compilation run at a time.
	building chan struct{}
}

type program struct{ path, version string }

// New returns a workshop that keeps its files below dir.
func New(dir string, secrets process.Secrets) *Workshop {
	return &Workshop{Dir: dir, Secrets: secrets, found: make(map[string]program), building: make(chan struct{}, 1)}
}

var _ tools.Workshop = (*Workshop)(nil)

// Check compiles a function and runs its examples. An example of a function that
// acts outside is a rehearsal, or does not run when it cannot be rehearsed.
func (w *Workshop) Check(ctx context.Context, f functions.Function) (tools.CodeReport, error) {
	d, problems := functions.Describe(f.Language, f.Source)
	report := tools.CodeReport{Problems: problems}
	if len(problems) > 0 {
		return report, nil
	}
	argv, problems, err := w.build(ctx, f)
	report.Problems = problems
	if err != nil || len(problems) > 0 {
		return report, err
	}
	for _, example := range f.Examples {
		result := tools.ExampleResult{}
		switch err := example.Validate(d); {
		case err != nil:
			result.Invalid = err
		case f.Outside && !d.Rehearsable && d.Network:
			result.Skipped = true
		default:
			env := map[string]string{}
			answer := example.Answer
			if f.Outside && d.Network {
				if answer == nil {
					answer = &functions.Answer{Status: 200, Body: "{}"}
				}
				for _, key := range d.Keys {
					env[key] = falseKey
				}
			} else {
				answer = nil
				if env, err = w.keys(d.Keys); err != nil {
					result.Invalid = err
					report.Examples = append(report.Examples, result)
					continue
				}
			}
			input, err := json.Marshal(example.Input)
			if err != nil {
				return report, err
			}
			outcome, err := w.run(ctx, argv, input, answer, d.Rehearsable, env, exampleTimeout)
			if err != nil {
				return report, err
			}
			result.Outcome, result.Wrong = outcome, example.Compare(outcome)
			result.Passed = len(result.Wrong) == 0
		}
		report.Examples = append(report.Examples, result)
	}
	return report, nil
}

// Try runs a function once for real.
func (w *Workshop) Try(ctx context.Context, f functions.Function, input json.RawMessage, limit time.Duration) (functions.Outcome, error) {
	d, problems := functions.Describe(f.Language, f.Source)
	if len(problems) > 0 {
		return functions.Outcome{}, problemError(problems)
	}
	if err := tools.Validate(d.Schema(), input); err != nil {
		return functions.Outcome{}, fmt.Errorf("%w: %w", tools.ErrInvalidInput, err)
	}
	argv, problems, err := w.build(ctx, f)
	if err != nil {
		return functions.Outcome{}, err
	}
	if len(problems) > 0 {
		return functions.Outcome{}, problemError(problems)
	}
	env, err := w.keys(d.Keys)
	if err != nil {
		return functions.Outcome{}, err
	}
	return w.run(ctx, argv, input, nil, d.Rehearsable, env, limit)
}

func problemError(problems []functions.Problem) error {
	return fmt.Errorf("the code does not compile: line %d: %s", problems[0].Line, problems[0].Message)
}

func (w *Workshop) keys(names []string) (map[string]string, error) {
	env := make(map[string]string, len(names))
	for _, name := range names {
		value, err := process.ResolveRef("secret:"+functions.SecretOf(name), w.Secrets)
		if err != nil {
			return nil, &functions.ExampleError{Code: functions.NoKey, Field: name, Message: fmt.Sprintf("%s has no value: %v", name, err)}
		}
		env[name] = value
	}
	return env, nil
}

// build returns the command that runs a function. The same code is built once.
func (w *Workshop) build(ctx context.Context, f functions.Function) ([]string, []functions.Problem, error) {
	path, version, err := w.find(ctx, f.Language)
	if err != nil {
		return nil, nil, err
	}
	select {
	case w.building <- struct{}{}:
		defer func() { <-w.building }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	harness := goHarness
	if f.Language == functions.Python {
		harness = pythonHarness
	}
	sum := sha256.New()
	for _, part := range []string{f.Language, version, string(harness), f.Source} {
		_, _ = fmt.Fprintf(sum, "%d\n%s", len(part), part)
	}
	dir := filepath.Join(w.Dir, "built", hex.EncodeToString(sum.Sum(nil)))
	argv := []string{filepath.Join(dir, "tool")}
	if f.Language == functions.Python {
		argv = []string{path, "-I", "-B", filepath.Join(dir, "runner.py"), filepath.Join(dir, "tool.py")}
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err == nil {
		return argv, nil, nil
	}
	if err := os.MkdirAll(filepath.Join(w.Dir, "built"), 0o700); err != nil {
		return nil, nil, err
	}
	temp, err := os.MkdirTemp(w.Dir, "build-")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	var problems []functions.Problem
	if f.Language == functions.Python {
		problems, err = buildPython(ctx, path, temp, f.Source)
	} else {
		problems, err = w.buildGo(ctx, path, temp, f.Source)
	}
	if err != nil || len(problems) > 0 {
		return nil, problems, err
	}
	if err := os.Rename(filepath.Join(temp, "out"), dir); err != nil {
		return nil, nil, err
	}
	return argv, nil, w.forget()
}

// forget removes the oldest builds past maxBuilt. One that is needed again is
// built again.
func (w *Workshop) forget() error {
	place := filepath.Join(w.Dir, "built")
	entries, err := os.ReadDir(place)
	if err != nil || len(entries) <= maxBuilt {
		return err
	}
	age := make(map[string]time.Time, len(entries))
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil {
			age[entry.Name()] = info.ModTime()
		}
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return age[a.Name()].Compare(age[b.Name()]) })
	for _, entry := range entries[:len(entries)-maxBuilt] {
		if err := os.RemoveAll(filepath.Join(place, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func writeFiles(dir string, files map[string][]byte) error {
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

var goMessage = regexp.MustCompile(`(?m)^tool/tool\.go:(\d+)(?::(\d+))?: (.*)$`)

func (w *Workshop) buildGo(ctx context.Context, path, dir, source string) ([]functions.Problem, error) {
	err := writeFiles(dir, map[string][]byte{"go.mod": []byte("module workshop\n\ngo 1.22\n"), "main.go": goHarness, "tool/tool.go": []byte(source), "out/.keep": nil})
	if err != nil {
		return nil, err
	}
	var out process.Bounded
	env := []string{
		"GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off", "GOENV=off", "CGO_ENABLED=0", "GO111MODULE=on",
	}
	outcome, err := process.Run(ctx, process.Spec{
		Argv: []string{path, "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", "out/tool", "."}, Dir: dir, Env: env,
		GoCache: cmp.Or(w.Cache, filepath.Join(w.Dir, "cache")), Stdout: &out, Stderr: &out, Timeout: buildTimeout,
	})
	if err = errors.Join(err, outcome.Err()); err != nil {
		return nil, fmt.Errorf("compile the tool: %w", err)
	}
	if outcome.ExitCode() == 0 {
		return nil, nil
	}
	var problems []functions.Problem
	for _, m := range goMessage.FindAllStringSubmatch(out.String(), -1) {
		line, _ := strconv.Atoi(m[1])
		column, _ := strconv.Atoi(m[2])
		problems = append(problems, functions.Problem{Line: line, Column: column, Code: functions.Syntax, Message: m[3]})
	}
	if len(problems) == 0 {
		return nil, fmt.Errorf("compile the tool: %s", strings.TrimSpace(out.String()))
	}
	return problems, nil
}

func buildPython(ctx context.Context, path, dir, source string) ([]functions.Problem, error) {
	if err := writeFiles(dir, map[string][]byte{"out/runner.py": pythonHarness, "out/tool.py": []byte(source)}); err != nil {
		return nil, err
	}
	var out, printed process.Bounded
	outcome, err := process.Run(ctx, process.Spec{
		Argv: []string{path, "-I", "-B", "out/runner.py", "--check", "out/tool.py"}, Dir: dir, Stdout: &out, Stderr: &printed, Timeout: exampleTimeout,
	})
	if err = errors.Join(err, outcome.Err()); err != nil {
		return nil, fmt.Errorf("check the tool: %w", err)
	}
	if outcome.ExitCode() != 0 {
		return nil, fmt.Errorf("check the tool: %s", strings.TrimSpace(printed.String()))
	}
	text := strings.TrimSpace(out.String())
	if text == "" {
		return nil, nil
	}
	problem := functions.Problem{Code: functions.Syntax}
	// The code can print too, before the line that says what is wrong.
	if err := json.Unmarshal([]byte(text[strings.LastIndex(text, "\n")+1:]), &problem); err != nil || problem.Message == "" {
		return nil, nil
	}
	return []functions.Problem{problem}, nil
}

// run calls a built function once. Its own errors are part of the outcome. watch
// says that the harness may follow its requests, because it has no client of its own.
func (w *Workshop) run(ctx context.Context, argv []string, input json.RawMessage, answer *functions.Answer, watch bool, env map[string]string, limit time.Duration) (functions.Outcome, error) {
	call, err := json.Marshal(struct {
		Input  json.RawMessage   `json:"input"`
		Answer *functions.Answer `json:"answer,omitempty"`
		Watch  bool              `json:"watch,omitempty"`
	}{input, answer, watch})
	if err != nil {
		return functions.Outcome{}, err
	}
	dir, err := os.MkdirTemp(w.Dir, "run-")
	if err != nil {
		return functions.Outcome{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	list := make([]string, 0, len(env))
	for name, value := range env {
		list = append(list, name+"="+value)
	}
	var out process.Bounded
	printed := process.Bounded{Limit: maxLog}
	outcome, err := process.Run(ctx, process.Spec{Argv: argv, Dir: dir, Stdin: string(call), Env: list, Stdout: &out, Stderr: &printed, Timeout: limit})
	result := functions.Outcome{Log: hide(printed.String(), env)}
	switch ended := outcome.Err(); {
	case err != nil:
		return result, err
	case ctx.Err() != nil:
		return result, ctx.Err()
	case errors.Is(ended, context.DeadlineExceeded):
		result.Error, result.Late, result.Uncertain = fmt.Sprintf("it took more than %s", limit), true, true
		return result, nil
	case ended != nil:
		return result, fmt.Errorf("%w: %w", tools.ErrUncertain, ended)
	case out.Truncated():
		result.Error, result.Uncertain = fmt.Sprintf("what came out is larger than %d KiB", tools.MaxOutput>>10), true
		return result, nil
	}
	var said functions.Outcome
	if err := json.Unmarshal([]byte(out.String()), &said); err != nil {
		result.Error, result.Uncertain = fmt.Sprintf("it ended with exit status %d and no result", outcome.ExitCode()), true
		return result, nil
	}
	result.Output, result.Sent, result.Error, result.Uncertain = said.Output, said.Sent, hide(said.Error, env), said.Uncertain
	return result, nil
}

// hide takes the values of the keys out of what the code printed or returned.
func hide(text string, env map[string]string) string {
	for name, value := range env {
		if len(value) >= 4 && value != falseKey {
			text = strings.ReplaceAll(text, value, "<"+name+">")
		}
	}
	return text
}
