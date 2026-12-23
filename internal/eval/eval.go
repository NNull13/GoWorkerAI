// Package eval runs evaluation cases through a workflow of a running daemon,
// scores the work with tests that the agents never see, and reports the runs.
package eval

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	defaultCases = "evals/cases"
	// defaultBranch is where a scratch repository starts when the workflow
	// has no integrate rule, which names its own branch.
	defaultBranch = "main"
	maxRepeat     = 1000
)

const usageLine = "usage: goworker eval list [--cases DIR] | run WORKFLOW [--profile P] [--input NAME] [--label NAME] [--cases DIR] [--only CASE,...] [--repeat N] [--timeout DURATION] [--approve] [--out FILE] | report RESULTS... [--out FILE]"

type exitError struct {
	code    int
	message string
}

func (e exitError) Error() string { return e.message }
func (e exitError) ExitCode() int { return e.code }

func usage(message string) error { return exitError{code: 2, message: message} }

// Deps are what the commands need from the program. list and report use none
// of them.
type Deps struct {
	Client   *client.Client
	StateDir string
	Adapters manifest.Adapters
	// FormatReport renders the full report of a task for a person.
	FormatReport func(client.TaskReport) string
}

// Offline reports whether args, the arguments after "eval", need no daemon.
func Offline(args []string) bool {
	return len(args) > 0 && (args[0] == "list" || args[0] == "report")
}

// Run executes the eval subcommand.
func Run(ctx context.Context, deps Deps, args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage(usageLine)
	}
	switch args[0] {
	case "list":
		return list(args[1:], out)
	case "run":
		return evaluate(ctx, deps, args[1:], out)
	case "report":
		return reportCommand(args[1:], out)
	}
	return usage("unknown eval command")
}

func list(args []string, out io.Writer) error {
	flags := newFlags()
	dir := flags.String("cases", defaultCases, "case directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return usage("invalid eval arguments")
	}
	cases, err := Cases(*dir)
	if err != nil {
		return err
	}
	for _, c := range cases {
		fmt.Fprintln(out, c.Name)
	}
	return nil
}

func newFlags() *flag.FlagSet {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

// runOptions are the arguments of eval run.
type runOptions struct {
	workflow string
	profile  string
	input    string
	label    string
	out      string
	repeat   int
	timeout  time.Duration // replaces the one of every case when set
	approve  bool
	cases    []Case
}

func parseRun(args []string, stateDir string) (runOptions, error) {
	var opts runOptions
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return opts, usage("eval run requires a workflow")
	}
	opts.workflow = args[0]
	flags := newFlags()
	dir := flags.String("cases", defaultCases, "case directory")
	only := flags.String("only", "", "cases to run, separated by commas")
	flags.StringVar(&opts.profile, "profile", "", "profile of every agent step")
	flags.StringVar(&opts.input, "input", "", "workflow input that receives the task text")
	flags.StringVar(&opts.label, "label", "", "name of the setup in the report")
	flags.StringVar(&opts.out, "out", filepath.Join(stateDir, "evals", "results.jsonl"), "results file")
	flags.IntVar(&opts.repeat, "repeat", 1, "runs of each case")
	flags.DurationVar(&opts.timeout, "timeout", 0, "timeout of each run")
	flags.BoolVar(&opts.approve, "approve", false, "accept the work when a person is asked to")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || opts.out == "" || opts.repeat < 1 || opts.repeat > maxRepeat || opts.timeout < 0 {
		return opts, usage("invalid eval arguments")
	}
	cases, err := Cases(*dir)
	if err != nil {
		return opts, err
	}
	if *only != "" {
		names := strings.Split(*only, ",")
		for _, name := range names {
			if !slices.ContainsFunc(cases, func(c Case) bool { return c.Name == name }) {
				return opts, usage("unknown case: " + name)
			}
		}
		cases = slices.DeleteFunc(cases, func(c Case) bool { return !slices.Contains(names, c.Name) })
	}
	if len(cases) == 0 {
		return opts, usage("no cases in " + *dir)
	}
	opts.cases = cases
	if opts.label == "" {
		opts.label = opts.workflow
		if opts.profile != "" {
			opts.label += " with " + opts.profile
		}
	}
	return opts, nil
}

// checkWorkflow refuses a workflow that cannot be evaluated with opts.
func (opts runOptions) checkWorkflow(catalog workflows.Catalog) error {
	flow, ok := catalog.Workflows[opts.workflow]
	if !ok {
		return usage("unknown workflow: " + opts.workflow)
	}
	if _, ok := catalog.Profiles[opts.profile]; opts.profile != "" && !ok {
		return usage("unknown profile: " + opts.profile)
	}
	has := func(kind workflows.StepKind) bool {
		return slices.ContainsFunc(flow.Steps, func(s workflows.Step) bool { return s.Kind == kind })
	}
	for _, c := range opts.cases {
		if has(workflows.StepApproval) && !opts.approve && c.Expect == ExpectDeliver {
			return usage("eval workflow must not contain an approval step unless --approve accepts the work in place of a person")
		}
		if !c.hidden && c.Expect != ExpectStop && !has(workflows.StepCheck) {
			return usage("eval workflow must contain a check step, because case " + c.Name + " has no hidden tests")
		}
		name := opts.inputOf(c)
		if !slices.ContainsFunc(flow.Inputs, func(in workflows.Input) bool { return in.Name == name }) {
			return usage(fmt.Sprintf("workflow %s has no input %s; name the one that receives the task text with --input", opts.workflow, name))
		}
	}
	return nil
}

func (opts runOptions) inputOf(c Case) string {
	if opts.input != "" {
		return opts.input
	}
	return c.Input
}

// evaluate runs every case and appends one result per run to the results file.
func evaluate(ctx context.Context, deps Deps, args []string, out io.Writer) (retErr error) {
	opts, err := parseRun(args, deps.StateDir)
	if err != nil {
		return err
	}
	c := deps.Client
	// Publishing the scratch projects supersedes pending approvals: refuse
	// while any work is unfinished.
	if err := evalRequireIdle(ctx, c); err != nil {
		return err
	}
	original, err := c.GetConfig(ctx)
	if err != nil {
		return err
	}
	catalog, err := manifest.Parse(original.Data, deps.Adapters)
	if err != nil {
		return err
	}
	if err := opts.checkWorkflow(catalog); err != nil {
		return err
	}
	versions, err := providerVersions(ctx, c)
	if err != nil {
		return err
	}
	results, err := openResults(opts.out)
	if err != nil {
		return err
	}
	defer func() {
		if err := results.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close eval results: %w", err))
		}
	}()
	scratchRoot := filepath.Join(deps.StateDir, "evals")
	if err := os.MkdirAll(scratchRoot, 0o700); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(scratchRoot, "run-")
	if err != nil {
		return err
	}
	// Removes scratch unless it holds a run kept for inspection.
	defer os.Remove(scratch)

	branch := defaultBranch
	if rule := workflows.EffectiveRails(catalog, "", opts.workflow).Git.Integrate; rule != nil {
		branch = rule.Into[0]
	}
	redact := newRedactor(deps.StateDir)
	run := &runner{
		client: c, workflow: opts.workflow, approve: opts.approve, branch: branch, versions: versions, redact: redact,
		saveReport: func(r Result, report client.TaskReport) (string, error) {
			return saveTaskReport(opts.out, r, redact(deps.FormatReport(report)))
		},
	}
	current := original.ID
	defer func() {
		if current == original.ID {
			return
		}
		_, err := c.PublishConfig(context.WithoutCancel(ctx), client.PublishConfigRequest{Expected: current, Config: original.Data, Confirm: true})
		if err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("restore original configuration: %w", err))
		}
	}()
	build, machine := readBuild(), readMachine()
	table := newProgress(out, opts.cases)
	var kept []string // scratch repositories of the runs that did not finish
	index := 0
	for repeat := 1; repeat <= opts.repeat; repeat++ {
		for _, item := range opts.cases {
			name := "eval-" + strconv.Itoa(index)
			index++
			repo, err := newScratchRepo(ctx, item, filepath.Join(scratch, name), branch)
			if err != nil {
				return err
			}
			timeout := item.timeout
			if opts.timeout > 0 {
				timeout = opts.timeout
			}
			project := manifest.Project{Root: repo.dir, Check: manifest.Command{Argv: item.CheckArgv(), Timeout: timeout.String()}}
			if item.MaxParallel > 0 {
				project.MaxParallel = &item.MaxParallel
			}
			config, err := scratchConfig(original.Data, name, project, opts.workflow, opts.profile)
			if err != nil {
				return err
			}
			published, err := c.PublishConfig(ctx, client.PublishConfigRequest{Expected: current, Config: config, Confirm: true})
			if err != nil {
				return err
			}
			current = published.ID
			text, err := os.ReadFile(filepath.Join(item.dir, "task.md"))
			if err != nil {
				return err
			}
			inputs, err := json.Marshal(map[string]string{opts.inputOf(item): string(text)})
			if err != nil {
				return err
			}
			r := Result{
				Case: item.Name, Repeat: repeat, Expect: item.Expect, Label: opts.label, Workflow: opts.workflow, Profile: opts.profile,
				Models: []ModelUsed{}, Build: build, Machine: machine,
			}
			if err := run.run(ctx, item, repo, name, inputs, timeout, &r); err != nil {
				return fmt.Errorf("case %s: %w; scratch retained at %s", item.Name, err, repo.dir)
			}
			if err := json.NewEncoder(results).Encode(r); err != nil {
				return err
			}
			table.add(r)
			if r.Outcome == OutcomeUnfinished {
				kept = append(kept, repo.dir)
				continue
			}
			// A later run must not find the work of this one.
			if err := os.RemoveAll(repo.dir); err != nil {
				return err
			}
		}
	}
	table.total()
	if len(kept) > 0 {
		return fmt.Errorf("%d of %d runs did not finish; scratch retained at %s", len(kept), index, strings.Join(kept, ", "))
	}
	return nil
}

func providerVersions(ctx context.Context, c *client.Client) (map[string]string, error) {
	report, err := c.Providers(ctx, false)
	if err != nil {
		return nil, err
	}
	versions := make(map[string]string)
	for _, p := range report.Providers {
		if p.Version != nil {
			versions[p.ID] = *p.Version
		}
	}
	return versions, nil
}

func openResults(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// saveTaskReport writes the full report of a task next to the results file and
// returns its path relative to it.
func saveTaskReport(results string, r Result, text string) (string, error) {
	dir := strings.TrimSuffix(filepath.Base(results), filepath.Ext(results)) + "-tasks"
	if err := os.MkdirAll(filepath.Join(filepath.Dir(results), dir), 0o700); err != nil {
		return "", err
	}
	// Start times keep the runs of separate invocations apart.
	name := fmt.Sprintf("%s-%s-%s.txt", fileName(r.Case), r.Task, r.StartedAt.Format("20060102T150405"))
	rel := filepath.Join(dir, name)
	return filepath.ToSlash(rel), os.WriteFile(filepath.Join(filepath.Dir(results), rel), []byte(text), 0o600)
}

// fileName replaces what a file name or a link should not hold.
func fileName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}

// newRedactor returns a function that replaces the paths of this machine, so
// results can be shared: the state directory and the user's home.
func newRedactor(stateDir string) func(string) string {
	var pairs []string
	add := func(path, name string) {
		if path == "" || path == string(filepath.Separator) {
			return
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
			pairs = append(pairs, resolved, name)
		}
		pairs = append(pairs, path, name)
	}
	add(stateDir, "STATE_DIR")
	if home, err := os.UserHomeDir(); err == nil {
		add(home, "~")
	}
	return strings.NewReplacer(pairs...).Replace
}

// evalRequireIdle refuses to run when a task is unfinished, so swapping the
// configuration cannot supersede or disturb live work.
func evalRequireIdle(ctx context.Context, c *client.Client) error {
	opts := client.ListTasksOptions{Limit: 1000}
	for {
		page, err := c.ListTasks(ctx, opts)
		if err != nil {
			return err
		}
		for _, t := range page.Tasks {
			switch t.Status {
			case client.TaskSucceeded, client.TaskFailed, client.TaskCancelled, client.TaskRejected:
			case client.TaskInterrupted:
				return fmt.Errorf("eval needs an idle hub: reconcile interrupted task %s first", t.ID)
			default:
				return fmt.Errorf("eval needs an idle hub: task %s is %s", t.ID, t.Status)
			}
		}
		if page.Next == "" {
			return nil
		}
		opts.Before = page.Next
	}
}
