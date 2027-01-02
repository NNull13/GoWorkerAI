// Package eval runs evaluation cases through a workflow of a running daemon,
// scores the work with tests that the agents never see, and reports the runs.
package eval

import (
	"cmp"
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

// Usage is the usage line of the eval command.
const Usage = "usage: goworker eval list [--cases DIR]" +
	"\n       goworker eval run WORKFLOW [--profile P] [--input NAME] [--label NAME] [--cases DIR] [--only CASE,...] [--repeat N] [--timeout DURATION] [--approve] [--out FILE]" +
	"\n       goworker eval report RESULTS... [--out FILE]"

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
		return usage(Usage)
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
		return slices.ContainsFunc(flow.AllSteps(), func(s workflows.Step) bool { return s.Kind == kind })
	}
	for _, c := range opts.cases {
		if has(workflows.StepApproval) && !opts.approve && c.answersApprovals() {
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

// coordinators returns the workflows with a step that waits for the tasks it
// launches.
func coordinators(catalog workflows.Catalog) map[string]bool {
	names := make(map[string]bool)
	for name, flow := range catalog.Workflows {
		if slices.ContainsFunc(flow.AllSteps(), func(s workflows.Step) bool { return s.Wake != nil }) {
			names[name] = true
		}
	}
	return names
}

func (opts runOptions) inputOf(c Case) string { return cmp.Or(opts.input, c.Input) }

// evaluate runs every case and appends one result per run to the results file.
func evaluate(ctx context.Context, deps Deps, args []string, out io.Writer) (retErr error) {
	opts, err := parseRun(args, deps.StateDir)
	if err != nil {
		return err
	}
	e, err := newEvaluation(ctx, deps, opts)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, e.close(ctx)) }()
	table := newProgress(out, opts.cases)
	var kept []string // scratch repositories of the runs that did not finish
	for repeat := 1; repeat <= opts.repeat; repeat++ {
		for _, c := range opts.cases {
			result, dir, err := e.runCase(ctx, c, repeat)
			if err != nil {
				return err
			}
			table.add(result)
			if result.Outcome == OutcomeUnfinished {
				kept = append(kept, dir)
			}
		}
	}
	table.total()
	if len(kept) > 0 {
		return fmt.Errorf("%d of %d runs did not finish; scratch retained at %s", len(kept), e.runs, strings.Join(kept, ", "))
	}
	return nil
}

// evaluation is what the runs of one eval run share.
type evaluation struct {
	opts     runOptions
	runner   *runner
	original client.Revision // restored at the end
	current  string          // the revision that is published now
	results  *os.File
	scratch  string // holds the repository of each run
	runs     int
	build    BuildInfo
	machine  MachineInfo
}

// newEvaluation checks that opts can run on the daemon and opens the results
// file. The caller must close the evaluation.
func newEvaluation(ctx context.Context, deps Deps, opts runOptions) (*evaluation, error) {
	c := deps.Client
	// Publishing the scratch projects supersedes pending approvals: refuse
	// while any work is unfinished.
	if err := requireIdle(ctx, c); err != nil {
		return nil, err
	}
	original, err := c.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	catalog, err := manifest.Parse(original.Data, deps.Adapters)
	if err != nil {
		return nil, err
	}
	if err := opts.checkWorkflow(catalog); err != nil {
		return nil, err
	}
	versions, err := providerVersions(ctx, c)
	if err != nil {
		return nil, err
	}
	results, err := openResults(opts.out)
	if err != nil {
		return nil, err
	}
	scratch, err := newScratch(deps.StateDir)
	if err != nil {
		return nil, errors.Join(err, results.Close())
	}
	branch := defaultBranch
	if rule := workflows.EffectiveRails(catalog, "", opts.workflow).Git.Integrate; rule != nil {
		branch = rule.Into[0]
	}
	redact := newRedactor(deps.StateDir)
	return &evaluation{
		opts: opts, original: original, current: original.ID, results: results, scratch: scratch,
		build: readBuild(), machine: readMachine(),
		runner: &runner{
			client: c, workflow: opts.workflow, coordinators: coordinators(catalog), approve: opts.approve, branch: branch, versions: versions, redact: redact,
			saveReport: func(r Result, report client.TaskReport) (string, error) {
				return saveTaskReport(opts.out, r, redact(deps.FormatReport(report)))
			},
		},
	}, nil
}

// close restores the configuration, also after ctx was cancelled.
func (e *evaluation) close(ctx context.Context) error {
	var restoreErr error
	if e.current != e.original.ID {
		if err := e.publish(context.WithoutCancel(ctx), e.original.Data); err != nil {
			restoreErr = fmt.Errorf("restore original configuration: %w", err)
		}
	}
	// This fails, as it should, when a repository was kept for inspection.
	_ = os.Remove(e.scratch)
	if err := e.results.Close(); err != nil {
		return errors.Join(restoreErr, fmt.Errorf("close eval results: %w", err))
	}
	return restoreErr
}

func (e *evaluation) publish(ctx context.Context, config json.RawMessage) error {
	published, err := e.runner.client.PublishConfig(ctx, client.PublishConfigRequest{Expected: e.current, Config: config, Confirm: true})
	if err != nil {
		return err
	}
	e.current = published.ID
	return nil
}

// runCase runs c once on a project of its own and stores the result. It
// removes the scratch repository, so that a later run does not find the work,
// unless the run did not finish: then it returns where the repository is.
func (e *evaluation) runCase(ctx context.Context, c Case, repeat int) (r Result, kept string, err error) {
	name := "eval-" + strconv.Itoa(e.runs)
	e.runs++
	repo, err := newScratchRepo(ctx, c, filepath.Join(e.scratch, name), e.runner.branch)
	if err != nil {
		return r, "", err
	}
	timeout := cmp.Or(e.opts.timeout, c.timeout)
	project := manifest.Project{Root: repo.dir, Check: manifest.Command{Argv: c.CheckArgv(), Timeout: timeout.String()}}
	if c.MaxParallel > 0 {
		project.MaxParallel = &c.MaxParallel
	}
	config, err := scratchConfig(e.original.Data, name, project, e.opts.workflow, e.opts.profile)
	if err != nil {
		return r, "", err
	}
	if err := e.publish(ctx, config); err != nil {
		return r, "", err
	}
	text, err := os.ReadFile(filepath.Join(c.dir, "task.md"))
	if err != nil {
		return r, "", err
	}
	inputs, err := json.Marshal(map[string]string{e.opts.inputOf(c): string(text)})
	if err != nil {
		return r, "", err
	}
	r = Result{
		Case: c.Name, Repeat: repeat, Expect: c.Expect, Label: e.opts.label, Workflow: e.opts.workflow, Profile: e.opts.profile,
		Models: []ModelUsed{}, Build: e.build, Machine: e.machine,
	}
	if err := e.runner.run(ctx, c, &repo, name, inputs, timeout, &r); err != nil {
		return r, "", fmt.Errorf("case %s: %w; scratch retained at %s", c.Name, err, repo.dir)
	}
	if err := json.NewEncoder(e.results).Encode(r); err != nil {
		return r, "", err
	}
	if r.Outcome == OutcomeUnfinished {
		return r, repo.dir, nil
	}
	return r, "", os.RemoveAll(repo.dir)
}

func newScratch(stateDir string) (string, error) {
	root := filepath.Join(stateDir, "evals")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "run-")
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
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	// A run that was cut while it wrote leaves a line without its end, and the
	// next result must not be glued to it.
	if err := endLine(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// endLine ends the last line of f when it has no end.
func endLine(f *os.File) error {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], info.Size()-1); err != nil || last[0] == '\n' {
		return err
	}
	_, err = f.WriteString("\n")
	return err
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

// requireIdle refuses to run when a task is unfinished, so swapping the
// configuration cannot supersede or disturb live work.
func requireIdle(ctx context.Context, c *client.Client) error {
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
