package eval

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Case defines one evaluation scenario loaded from disk.
type Case struct {
	Name    string `yaml:"name"`
	Input   string `yaml:"workflow"`
	Check   string `yaml:"check"`
	Timeout string `yaml:"timeout"`
	dir     string
}

type evalResult struct {
	Case        string `json:"case"`
	CheckPass   bool   `json:"check_pass"`
	FixAttempts int    `json:"fix_attempts"`
	TokensIn    *int64 `json:"tokens_in"`
	TokensOut   *int64 `json:"tokens_out"`
	Cost        *int64 `json:"cost_micro_usd"`
	WallMS      int64  `json:"wall_time_ms"`
}

// Cases loads evaluation cases from dir.
func Cases(dir string) ([]Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var cases []Case
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(filepath.Join(p, "case.yaml"))
		if err != nil {
			return nil, err
		}
		var c Case
		if err := yaml.Unmarshal(data, &c); err != nil {
			return nil, err
		}
		if c.Name == "" || c.Input == "" || c.Check != "go test ./..." {
			return nil, fmt.Errorf("invalid case %s", p)
		}
		if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid timeout in %s", p)
		}
		c.dir = p
		cases = append(cases, c)
	}
	return cases, nil
}

type exitError struct {
	code    int
	message string
}

func (e exitError) Error() string { return e.message }
func (e exitError) ExitCode() int { return e.code }

func usage(message string) error { return exitError{code: 2, message: message} }

// Run executes the eval subcommand.
func Run(ctx context.Context, c *client.Client, state string, adapters manifest.Adapters, args []string, out io.Writer) (retErr error) {
	if len(args) == 0 {
		return usage("usage: goworker eval list [--cases DIR] | run WORKFLOW --profile P [--cases DIR] [--out FILE]")
	}
	mode := args[0]
	rest := args[1:]
	workflow := ""
	if mode == "run" {
		if len(rest) == 0 {
			return usage("eval run requires a workflow")
		}
		workflow = rest[0]
		rest = rest[1:]
	} else if mode != "list" {
		return usage("unknown eval command")
	}
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("cases", "evals/cases", "case directory")
	profile := flags.String("profile", "", "profile")
	output := flags.String("out", "", "report")
	if flags.Parse(rest) != nil || flags.NArg() != 0 || (mode == "run" && *profile == "") {
		return usage("invalid eval arguments")
	}
	cases, err := Cases(*dir)
	if err != nil {
		return err
	}
	if mode == "list" {
		for _, item := range cases {
			fmt.Fprintln(out, item.Name)
		}
		return nil
	}
	// eval run republishes the active configuration with scratch projects, and a
	// publish supersedes pending approvals: refuse while any work is unfinished.
	if err := evalRequireIdle(ctx, c); err != nil {
		return err
	}
	rev, err := c.GetConfig(ctx)
	if err != nil {
		return err
	}
	catalog, err := manifest.Parse(rev.Data, adapters)
	if err != nil {
		return err
	}
	w, ok := catalog.Workflows[workflow]
	if !ok {
		return usage("unknown workflow: " + workflow)
	}
	if _, ok = catalog.Profiles[*profile]; !ok {
		return usage("unknown profile: " + *profile)
	}
	hasCheck := false
	for _, s := range w.Steps {
		if s.Kind == workflows.StepApproval {
			return usage("eval workflow must not contain an approval step")
		}
		if s.Kind == workflows.StepCheck {
			hasCheck = true
		}
	}
	if !hasCheck {
		return usage("eval workflow must contain a check step")
	}
	var config struct {
		APIVersion  string                       `json:"apiVersion"`
		Language    string                       `json:"language,omitempty"`
		Executables map[string]string            `json:"executables,omitempty"`
		Tools       json.RawMessage              `json:"tools,omitempty"`
		Projects    map[string]manifest.Project  `json:"projects"`
		Profiles    map[string]manifest.Profile  `json:"profiles"`
		Workflows   map[string]manifest.Workflow `json:"workflows"`
		Approvals   manifest.Approvals           `json:"approvals"`
	}
	if err := json.Unmarshal(rev.Data, &config); err != nil {
		return err
	}
	if *output == "" {
		*output = filepath.Join(state, "evals", "results.jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(*output), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(*output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close eval results: %w", closeErr))
		}
	}()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	scratchRoot := filepath.Join(state, "evals")
	if err := os.MkdirAll(scratchRoot, 0700); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(scratchRoot, "run-")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(scratch)
		}
	}()
	current := rev.ID
	defer func() {
		if current == rev.ID {
			return
		}
		_, err := c.PublishConfig(context.WithoutCancel(ctx), client.PublishConfigRequest{Expected: current, Config: rev.Data, Confirm: true})
		if err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("restore original configuration: %w", err))
		}
	}()
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "CASE\tPASS\tFIXES\tTOKENS IN\tTOKENS OUT\tCOST MICRO USD\tWALL MS")
	var results []evalResult
	for i, item := range cases {
		repo := filepath.Join(scratch, fmt.Sprintf("case-%d", i))
		if err := copyEvalRepo(filepath.Join(item.dir, "repo"), repo); err != nil {
			return err
		}
		for _, argv := range [][]string{{"init", "--quiet"}, {"add", "."}, {"-c", "user.name=GoWorker Eval", "-c", "user.email=eval@goworker.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Initial case"}} {
			cmd := exec.CommandContext(ctx, "git", argv...)
			cmd.Dir = repo
			if b, e := cmd.CombinedOutput(); e != nil {
				return fmt.Errorf("git %v: %w: %s", argv, e, b)
			}
		}
		project := fmt.Sprintf("eval-%d", i)
		config.Projects[project] = manifest.Project{Root: repo, Check: manifest.Command{Argv: []string{"go", "test", "./..."}, Timeout: item.Timeout}}
		wf := config.Workflows[workflow]
		wf.Projects = append(wf.Projects, project)
		for j := range wf.Steps {
			if wf.Steps[j].Type == "agent" {
				wf.Steps[j].Profile = *profile
			}
		}
		config.Workflows[workflow] = wf
		data, err := json.Marshal(config)
		if err != nil {
			return err
		}
		published, err := c.PublishConfig(ctx, client.PublishConfigRequest{Expected: current, Config: data, Confirm: true})
		if err != nil {
			return err
		}
		current = published.ID
		issue, err := os.ReadFile(filepath.Join(item.dir, "task.md"))
		if err != nil {
			return err
		}
		inputs, _ := json.Marshal(map[string]string{item.Input: string(issue)})
		start := time.Now()
		task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: workflow, Project: project, Inputs: inputs})
		if err != nil {
			return err
		}
		deadline, _ := time.ParseDuration(item.Timeout)
		caseCtx, cancel := context.WithTimeout(ctx, deadline)
		for {
			task, err = c.GetTask(caseCtx, task.ID)
			if err != nil {
				break
			}
			if task.Status == client.TaskSucceeded || task.Status == client.TaskFailed || task.Status == client.TaskCancelled || task.Status == client.TaskInterrupted || task.Status == client.TaskRejected || task.Status == client.TaskAwaitingApproval {
				break
			}
			select {
			case <-caseCtx.Done():
				err = caseCtx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			if err != nil {
				break
			}
		}
		cancel()
		if err != nil {
			cleanup = false
			_, _ = c.CancelTask(context.WithoutCancel(ctx), task.ID)
			return fmt.Errorf("case %s: %w; scratch retained at %s", item.Name, err, scratch)
		}
		if task.Status == client.TaskInterrupted {
			cleanup = false
			return fmt.Errorf("case %s interrupted; scratch retained at %s", item.Name, scratch)
		}
		if task.Status == client.TaskAwaitingApproval {
			cleanup = false
			return fmt.Errorf("case %s unexpectedly awaits approval", item.Name)
		}
		events, err := c.TaskEvents(ctx, task.ID)
		if err != nil {
			return err
		}
		r := evalResult{Case: item.Name, WallMS: time.Since(start).Milliseconds()}
		for _, ev := range events {
			if ev.Kind == "fix_attempt_started" {
				r.FixAttempts++
			}
			if ev.Kind == "step_completed" && ev.Step >= 0 && ev.Step < len(w.Steps) && w.Steps[ev.Step].Kind == workflows.StepCheck {
				r.CheckPass = true
			}
			if ev.Kind == "check_failed" {
				r.CheckPass = false
			}
		}
		usageReport, err := c.Usage(ctx, 2)
		if err != nil {
			return err
		}
		var unknownIn, unknownOut, unknownCost bool
		for _, a := range usageReport.Attempts {
			if a.TaskID != task.ID {
				continue
			}
			unknownIn = unknownIn || a.TokensIn == nil
			unknownOut = unknownOut || a.TokensOut == nil
			unknownCost = unknownCost || a.CostMicroUSD == nil
			r.TokensIn = addEval(r.TokensIn, a.TokensIn)
			r.TokensOut = addEval(r.TokensOut, a.TokensOut)
			r.Cost = addEval(r.Cost, a.CostMicroUSD)
		}
		if unknownIn {
			r.TokensIn = nil
		}
		if unknownOut {
			r.TokensOut = nil
		}
		if unknownCost {
			r.Cost = nil
		}
		if err := json.NewEncoder(f).Encode(r); err != nil {
			return err
		}
		results = append(results, r)
		fmt.Fprintf(table, "%s\t%t\t%d\t%s\t%s\t%s\t%d\n", r.Case, r.CheckPass, r.FixAttempts, evalNumber(r.TokensIn), evalNumber(r.TokensOut), evalNumber(r.Cost), r.WallMS)
	}
	var total evalResult
	passed := 0
	for _, r := range results {
		if r.CheckPass {
			passed++
		}
		total.FixAttempts += r.FixAttempts
		total.WallMS += r.WallMS
		total.TokensIn = addEval(total.TokensIn, r.TokensIn)
		total.TokensOut = addEval(total.TokensOut, r.TokensOut)
		total.Cost = addEval(total.Cost, r.Cost)
	}
	for _, r := range results {
		if r.TokensIn == nil {
			total.TokensIn = nil
		}
		if r.TokensOut == nil {
			total.TokensOut = nil
		}
		if r.Cost == nil {
			total.Cost = nil
		}
	}
	fmt.Fprintf(table, "TOTAL\t%d/%d\t%d\t%s\t%s\t%s\t%d\n", passed, len(results), total.FixAttempts, evalNumber(total.TokensIn), evalNumber(total.TokensOut), evalNumber(total.Cost), total.WallMS)
	return table.Flush()
}

func addEval(a, b *int64) *int64 {
	if b == nil {
		return a
	}
	if a == nil {
		v := *b
		return &v
	}
	*a += *b
	return a
}

func evalNumber(n *int64) string {
	if n == nil {
		return "null"
	}
	return strconv.FormatInt(*n, 10)
}

// CopyRepo copies a case's fixture repository into dst.
func CopyRepo(c Case, dst string) error { return copyEvalRepo(filepath.Join(c.dir, "repo"), dst) }

func copyEvalRepo(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported case file %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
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
