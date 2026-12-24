package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Deps supplies composition-root wiring to the operator CLI without importing
// concrete agent adapters into internal/cli.
type Deps struct {
	Registry *agents.Registry
	Adapters manifest.Adapters
	Auth     map[string]func(ctx context.Context, executable string) string
	Flags    map[string]func(access string, network bool) ([]string, error)
	Warnings map[string]string
	// StateDir is the private daemon state directory, where artifacts live.
	StateDir string
}

// Run dispatches one operator CLI command. globals holds the global flags the
// user passed, rendered for shell reuse, so printed hints reach the same daemon.
func Run(ctx context.Context, deps Deps, c *client.Client, args []string, globals string) error {
	return withUsage(args[0], dispatch(ctx, deps, c, args, globals))
}

func dispatch(ctx context.Context, deps Deps, c *client.Client, args []string, globals string) error {
	switch args[0] {
	case "init":
		return InitCommand(ctx, args[1:])
	case "config":
		return ConfigCommand(ctx, deps.Adapters, c, args[1:])
	case "submit":
		return submit(ctx, c, args[1:])
	case "resubmit":
		return resubmit(ctx, c, args[1:])
	case "version":
		if len(args) != 1 {
			return usage(Usage("version"))
		}
		info, _ := debug.ReadBuildInfo()
		_, err := fmt.Println(versionText(info))
		return err
	case "doctor":
		if len(args) > 2 {
			return usage(Usage("doctor"))
		}
		return doctor(ctx, deps, c, args[1:])
	case "list", "status", "cancel", "repin", "pause", "resume", "approvals":
		return control(ctx, deps.Adapters, c, args, globals)
	case "autonomy":
		return autonomyCommand(ctx, c, args[1:])
	case "diff":
		return diffCommand(ctx, c, args[1:])
	case "choose":
		return choosePath(ctx, c, args[1:])
	case "handle":
		return handleTask(ctx, c, args[1:])
	case "deliver":
		return deliverTask(ctx, c, args[1:])
	case "approve", "reject":
		return decide(ctx, c, args)
	case "request-changes":
		return requestChanges(ctx, c, args)
	case "inbox", "next":
		return inboxCommand(ctx, c, args, globals)
	case "recover":
		return recoverCommand(ctx, c, args[1:])
	case "usage":
		return usageReport(ctx, c, args[1:])
	case "report":
		return reportCommand(ctx, c, args[1:])
	case "logs":
		return logsCommand(ctx, c, args[1:])
	case "team":
		return TeamCommand(ctx, c, args[1:], os.Stdout)
	case "triggers":
		return triggersCommand(ctx, c, args[1:])
	case "storage":
		return storageCommand(ctx, c, args[1:])
	case "token":
		return tokenCommand(ctx, c, args[1:])
	case "whoami":
		if len(args) != 1 {
			return usage(Usage("whoami"))
		}
		return printResult(c.WhoAmI(ctx))
	case "watch":
		if len(args) != 2 {
			return usage(Usage("watch"))
		}
		return watch(ctx, deps.Adapters, c, args[1])
	case "wait":
		return waitCommand(ctx, c, args[1:])
	default:
		return unknownCommand(args[0])
	}
}

// ConfigCommand runs goworker config validate|apply|show.
func ConfigCommand(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	if len(args) == 1 && args[0] == "show" {
		rev, err := c.GetConfig(ctx)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)})
	}
	if len(args) < 2 || (args[0] != "apply" && args[0] != "validate" && args[0] != "try") {
		return usage(Usage("config"))
	}
	payload, err := manifest.LoadSnapshot(args[1], adapters)
	if err != nil {
		return invalidFileError{err}
	}
	catalog, err := manifest.Parse(payload, adapters)
	if err != nil {
		return invalidFileError{err}
	}
	if args[0] == "try" {
		return tryDecision(catalog, args[2:])
	}
	warnings := manifest.Warnings(catalog)
	if args[0] == "validate" {
		withRails := len(args) == 3 && args[2] == "--json"
		if len(args) != 2 && !withRails {
			return usage(Usage("config"))
		}
		printWarnings(warnings)
		result := map[string]any{"valid": true}
		if len(warnings) > 0 {
			result["warnings"] = warnings
		}
		if withRails {
			result["rails"] = effectiveRails(catalog)
		}
		return printJSON(result)
	}
	flags := flag.NewFlagSet("config apply", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	expect := flags.String("expect", "current", "expected revision, none or current")
	yes := flags.Bool("yes", false, "confirm reviewed authority changes")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *expect == "" {
		return usage(Usage("config"))
	}
	printWarnings(warnings)
	if *expect == "current" {
		if *expect, err = CurrentRevision(ctx, c); err != nil {
			return err
		}
		AfterCurrentRevision()
	}
	rev, err := c.PublishConfig(ctx, client.PublishConfigRequest{
		Config: payload, Expected: *expect, Confirm: *yes,
	})
	if err != nil {
		return err
	}
	result := map[string]any{"revision": rev.ID}
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	return printJSON(result)
}

// effectiveRails maps each workflow to the effective rails on each of its
// projects.
func effectiveRails(cat workflows.Catalog) map[string]map[string]workflows.Rails {
	out := make(map[string]map[string]workflows.Rails, len(cat.Workflows))
	for id, w := range cat.Workflows {
		out[id] = make(map[string]workflows.Rails, len(w.Projects))
		for _, project := range w.Projects {
			out[id][project] = workflows.EffectiveRails(cat, project, id)
		}
	}
	return out
}

func printWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
}

// AfterCurrentRevision is a test seam called between reading the current
// revision and publishing against it.
var AfterCurrentRevision = func() {}

// codeNotFound is the API error code for a missing task, approval or
// configuration.
const codeNotFound = "NOT_FOUND"

// CurrentRevision returns the active revision ID, or "none" when nothing is
// active. The daemon still compares it atomically at publish time.
func CurrentRevision(ctx context.Context, c *client.Client) (string, error) {
	rev, err := c.GetConfig(ctx)
	var api *client.APIError
	if errors.As(err, &api) && api.Code == codeNotFound {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	return rev.ID, nil
}

func submit(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 {
		return usage(Usage("submit"))
	}
	flags := flag.NewFlagSet("submit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	project := flags.String("project", "", "project ID")
	input := flags.String("input", "", "JSON input file or - for stdin")
	key := flags.String("key", "", "idempotency key")
	base := flags.String("base", "", "task whose work the new one starts from")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *project == "" {
		return usage(Usage("submit"))
	}
	data := []byte("{}")
	if *input != "" {
		var err error
		data, err = readInput(*input)
		if err != nil {
			return usage(err.Error())
		}
	}
	task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{
		Workflow: args[0], Project: *project, Inputs: data, Key: *key, BaseTask: *base,
	})
	if err != nil {
		return err
	}
	return printJSON(task)
}

// visibleTasks hides handled tasks unless all is set. It keeps an empty list
// a JSON array.
func visibleTasks(list []client.Task, all bool) []client.Task {
	if all {
		return list
	}
	open := make([]client.Task, 0, len(list))
	for _, task := range list {
		if !task.Handled {
			open = append(open, task)
		}
	}
	return open
}

// listTasks lists every unfinished task and the newest finished ones. When
// older finished tasks remain, it says on stderr how to read them.
func listTasks(ctx context.Context, c *client.Client, args []string) (client.TaskPage, error) {
	flags := flag.NewFlagSet("list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	all := flags.Bool("all", false, "include handled tasks")
	before := flags.String("before", "", "list finished tasks older than TASK")
	commit := flags.String("commit", "", "find the task whose work a commit brought")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *commit != "" && (*all || *before != "") {
		return client.TaskPage{}, usage(Usage("list"))
	}
	if *commit != "" {
		return tasksOfCommit(ctx, c, *commit)
	}
	page, err := c.ListTasks(ctx, client.ListTasksOptions{Before: *before})
	if err != nil {
		return client.TaskPage{}, err
	}
	if page.Next != "" {
		fmt.Fprintf(os.Stderr, "older finished tasks: goworker list --before %s\n", page.Next)
	}
	page.Tasks = visibleTasks(page.Tasks, *all)
	return page, nil
}

// minCommitPrefix is the shortest commit ID that tasksOfCommit looks for, as
// long as the ones git abbreviates.
const minCommitPrefix = 7

// tasksOfCommit finds, in the whole history, the task that commit belongs to:
// it is the commit of the task's branch or the one that brought the work into
// another branch. commit may be a prefix of the ID.
func tasksOfCommit(ctx context.Context, c *client.Client, commit string) (client.TaskPage, error) {
	if len(commit) < minCommitPrefix {
		return client.TaskPage{}, usage(fmt.Sprintf("--commit needs at least %d characters", minCommitPrefix))
	}
	var found []client.Task
	opts := client.ListTasksOptions{Limit: 1000}
	for {
		page, err := c.ListTasks(ctx, opts)
		if err != nil {
			return client.TaskPage{}, err
		}
		for _, task := range page.Tasks {
			if task.Delivery != nil && strings.HasPrefix(task.Delivery.Commit, commit) ||
				task.Integration != nil && strings.HasPrefix(task.Integration.Commit, commit) {
				found = append(found, task)
			}
		}
		if page.Next == "" {
			break
		}
		opts.Before = page.Next
	}
	if len(found) == 0 {
		return client.TaskPage{}, ExitError{Code: 3, Message: "no task has commit " + commit}
	}
	return client.TaskPage{Tasks: found}, nil
}

func handleTask(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("handle"))
	}
	flags := flag.NewFlagSet("handle", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	note := flags.String("note", "", "why the task needs no further action")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || strings.TrimSpace(*note) == "" {
		return usage(Usage("handle"))
	}
	// The daemon checks the submitted length before it trims; do the same.
	if len(*note) > client.MaxHandledNoteBytes {
		return usage(fmt.Sprintf("note is longer than %d bytes", client.MaxHandledNoteBytes))
	}
	trimmed := strings.TrimSpace(*note)
	response, err := c.HandleTask(ctx, args[0], trimmed)
	if err != nil {
		return err
	}
	return printJSON(response)
}

// deliverTask merges the work of a succeeded task into a local branch.
func deliverTask(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("deliver"))
	}
	flags := flag.NewFlagSet("deliver", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var req client.DeliverTaskRequest
	flags.StringVar(&req.Into, "into", "", "local branch that gets the work")
	flags.BoolVar(&req.KeepBranch, "keep-branch", false, "keep the task branch")
	flags.BoolVar(&req.DryRun, "dry-run", false, "only say whether the work merges")
	flags.StringVar(&req.ConfirmProtected, "confirm-protected", "", "repeat the name of a protected target branch")
	squash := flags.Bool("squash", false, "add the work as one commit")
	merge := flags.Bool("merge", false, "add a merge commit")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *squash && *merge {
		return usage(Usage("deliver"))
	}
	switch {
	case *squash:
		req.Method = workflows.IntegrateSquash
	case *merge:
		req.Method = workflows.IntegrateMerge
	}
	result, err := c.DeliverTask(ctx, args[0], req)
	if req.ConfirmProtected == "" && errors.Is(err, &client.APIError{Code: "RAIL_BLOCKED"}) && promptIsTTY() {
		result, err = deliverProtected(ctx, c, args[0], req)
	}
	if err != nil {
		return err
	}
	if req.DryRun && result.State == client.IntegrationPending {
		fmt.Fprintf(os.Stderr, "merges cleanly into %s; nothing was changed and the project check did not run\n", result.Into)
	}
	return printJSON(result)
}

// deliverProtected repeats a delivery that was refused because its target is
// protected, once the work merges and the person at the terminal typed the
// branch's name.
func deliverProtected(ctx context.Context, c *client.Client, id string, req client.DeliverTaskRequest) (client.Integration, error) {
	req.DryRun = true
	plan, err := c.DeliverTask(ctx, id, req)
	if err != nil || plan.State != client.IntegrationPending {
		return plan, err
	}
	if !confirmProtected(id, plan) {
		return client.Integration{}, ExitError{Code: 1, Message: "delivery not confirmed"}
	}
	req.DryRun, req.Into, req.ConfirmProtected = false, plan.Into, plan.Into
	return c.DeliverTask(ctx, id, req)
}

// confirmProtected asks for the name of the protected branch that gets the work.
func confirmProtected(id string, plan client.Integration) bool {
	tested := "The project check must pass on the merged work first."
	if plan.Untested {
		tested = "The project has no check: nothing was tested."
	}
	fmt.Fprintf(promptOut, "%s is a protected branch. %s\nType the branch name to deliver task %s into it: ", plan.Into, tested, id)
	answer, _ := bufio.NewReader(promptIn).ReadString('\n')
	return strings.TrimSpace(answer) == plan.Into
}

func resubmit(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("resubmit"))
	}
	flags := flag.NewFlagSet("resubmit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cancel := flags.Bool("cancel", false, "cancel a paused task first")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage(Usage("resubmit"))
	}
	source, err := c.GetTask(ctx, args[0])
	if err != nil {
		return err
	}
	switch source.Status {
	case client.TaskPaused:
		if !*cancel {
			return fmt.Errorf("task %s is paused; use --cancel to cancel it before resubmitting", source.ID)
		}
		accepted, err := c.CancelTask(ctx, source.ID)
		if err != nil {
			return fmt.Errorf("cancel source task: %w", err)
		}
		if !accepted.Accepted {
			return errors.New("cancel source task: cancellation was not accepted")
		}
		current, err := c.GetTask(ctx, source.ID)
		if err != nil {
			return err
		}
		if current.Status != client.TaskCancelled {
			return fmt.Errorf("source task is %s after cancellation; retry once it is terminal", current.Status)
		}
	case client.TaskFailed, client.TaskRejected, client.TaskCancelled, client.TaskInterrupted, client.TaskSucceeded:
	default:
		return fmt.Errorf("task %s is %s; resubmit requires a terminal or paused task", source.ID, source.Status)
	}
	task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{
		Workflow: source.Workflow, Project: source.Project, Inputs: source.Inputs, BaseTask: source.BaseTask,
	})
	if err != nil {
		return err
	}
	return printJSON(task)
}

// utf8BOM starts a file that some Windows editors save; it is not content.
var utf8BOM = []byte("\xef\xbb\xbf")

func readInput(path string) ([]byte, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		input = f
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(input, int64(limit+1+len(utf8BOM))))
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, utf8BOM)
	if len(data) > limit || !json.Valid(data) {
		return nil, fmt.Errorf("input must be valid JSON of at most %d bytes", limit)
	}
	return data, nil
}

func control(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string, globals string) error {
	var response any
	var err error
	switch {
	case args[0] == "list":
		response, err = listTasks(ctx, c, args[1:])
	case args[0] == "status" && len(args) == 1:
		response, err = c.Hub(ctx)
	case args[0] == "status" && len(args) == 2:
		return statusTask(ctx, c, args[1], func(task client.Task) { printDelivery(ctx, adapters, c, task) })
	case args[0] == "cancel" && len(args) == 2:
		response, err = c.CancelTask(ctx, args[1])
	case args[0] == "cancel" && len(args) == 3 && args[2] == "--tree":
		response, err = c.CancelTaskTree(ctx, args[1])
	case args[0] == "repin" && len(args) == 2:
		response, err = c.RepinTask(ctx, args[1])
	case args[0] == "pause" && len(args) == 1:
		response, err = c.Pause(ctx, "")
	case args[0] == "pause" && len(args) == 3 && args[1] == "--reason":
		response, err = c.Pause(ctx, args[2])
	case args[0] == "resume" && len(args) == 1:
		response, err = c.Resume(ctx)
	case args[0] == "resume" && len(args) == 2 && args[1] == "--force":
		response, err = c.ResumeForce(ctx)
	case args[0] == "approvals" && (len(args) == 1 || len(args) == 2 && args[1] == "list"):
		response, err = c.ListApprovals(ctx)
	case args[0] == "approvals" && len(args) == 3 && args[1] == "show":
		var approval client.Approval
		approval, err = resolveApproval(ctx, c, args[2])
		if err == nil && approval.State == client.ApprovalPending {
			PrintDecisionHints(os.Stderr, approval, globals)
		}
		response = approval
	default:
		return usage(Usage(args[0]))
	}
	if err != nil {
		return err
	}
	return printJSON(response)
}

// PrintDecisionHints writes the copy-pasteable decision commands for a pending
// approval. It writes to w (stderr) so the JSON on stdout stays
// machine-readable. globals is inserted after "goworker" and is empty or ends
// with a space.
func PrintDecisionHints(w io.Writer, a client.Approval, globals string) {
	fmt.Fprintf(w, "approve: goworker %sapprove %s --hash %s\nreject:  goworker %sreject %s --reason \"...\"\n",
		globals, a.ID, a.Hash, globals, a.ID)
	if a.MaxRevisions == 0 {
		return
	}
	fmt.Fprintf(w, "revisions: %d of %d requested\n", a.Revisions, a.MaxRevisions)
	if a.Revisions < a.MaxRevisions {
		fmt.Fprintf(w, "changes: goworker %srequest-changes %s --hash %s --feedback \"...\"\n", globals, a.ID, a.Hash)
	}
}

// ShellQuote quotes s for a POSIX shell only when it needs quoting.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// printDelivery writes checkout hints to stderr so stdout stays machine-readable.
func printDelivery(ctx context.Context, adapters manifest.Adapters, c *client.Client, task client.Task) {
	if task.Delivery == nil {
		return
	}
	delivery := task.Delivery
	if done := task.Integration; done != nil && done.State == client.IntegrationDelivered {
		fmt.Fprintf(os.Stderr, "delivered into %s (commit %.7s)\n", done.Into, done.Commit)
		if !done.KeepBranch {
			return
		}
	}
	fmt.Fprintf(os.Stderr, "branch: %s (commit %.7s)\n", delivery.Branch, delivery.Commit)
	revision, err := c.GetConfig(ctx)
	if err != nil || revision.ID != task.Revision {
		return
	}
	cfg, err := manifest.Parse(revision.Data, adapters)
	if err != nil {
		return
	}
	if root := cfg.Projects[task.Project].Root; root != "" {
		fmt.Fprintf(os.Stderr, "checkout: git -C %s switch %s\n", ShellQuote(root), ShellQuote(delivery.Branch))
	}
}

func decide(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return usage(Usage(args[0]))
	}
	approve := args[0] == "approve"
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "subject hash or a prefix of at least 12 characters")
	reason := flags.String("reason", "", "decision reason")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (!approve && *reason == "") {
		return usage(Usage(args[0]))
	}
	askUser := approve && *hash == ""
	if askUser && !promptIsTTY() {
		return usage("approve needs --hash when input is not a terminal")
	}
	approval, err := resolveApproval(ctx, c, args[1])
	if err != nil {
		return err
	}
	if askUser {
		if !confirmApproval(approval) {
			return ExitError{Code: 1, Message: "approval not confirmed"}
		}
	} else if err := checkHash(approval, *hash); err != nil {
		return err
	}
	decision := client.DecisionReject
	if approve {
		decision = client.DecisionApprove
	}
	response, err := c.Decide(ctx, approval.ID, client.DecisionRequest{Decision: decision, Hash: approval.Hash, Reason: *reason})
	if err != nil {
		return err
	}
	return printJSON(response)
}

// approvalIDPrefix starts every approval ID; any other reference is a task ID.
const approvalIDPrefix = "ap_"

// minHashPrefix is the shortest subject hash prefix that identifies an approval.
const minHashPrefix = 12

// resolveApproval finds the approval ref names: an approval ID, or the single
// pending approval of a task.
func resolveApproval(ctx context.Context, c *client.Client, ref string) (client.Approval, error) {
	if strings.HasPrefix(ref, approvalIDPrefix) {
		return c.GetApproval(ctx, ref)
	}
	pending, err := c.ListApprovals(ctx)
	if err != nil {
		return client.Approval{}, err
	}
	i := slices.IndexFunc(pending.Approvals, func(a client.Approval) bool { return a.TaskID == ref })
	if i < 0 {
		return client.Approval{}, ExitError{Code: 3, Message: "task " + ref + " has no pending approval"}
	}
	return pending.Approvals[i], nil
}

// checkHash accepts an empty hash or a prefix of the approval's current hash
// that is at least minHashPrefix long. A hash that is not a prefix is stale.
func checkHash(approval client.Approval, given string) error {
	switch {
	case given == "":
		return nil
	case !strings.HasPrefix(approval.Hash, given):
		return ExitError{Code: 4, Message: "hash does not match the current approval; read it again with: goworker approvals show " + approval.ID}
	case len(given) < minHashPrefix && given != approval.Hash:
		return usage(fmt.Sprintf("--hash needs at least %d characters", minHashPrefix))
	}
	return nil
}

// Test seams for the approve and deliver prompts.
var (
	promptIn    io.Reader = os.Stdin
	promptIsTTY           = stdinIsTerminal
	promptOut   io.Writer = os.Stderr
)

// stdinIsTerminal reports whether stdin is an interactive terminal: a
// character device other than /dev/null.
func stdinIsTerminal() bool {
	in, err := os.Stdin.Stat()
	if err != nil || in.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(in, null)
}

// confirmApproval shows what approving authorizes and asks y/N.
func confirmApproval(approval client.Approval) bool {
	var subject struct {
		Evidence []struct {
			Step string `json:"step"`
		} `json:"evidence"`
	}
	_ = json.Unmarshal(approval.Subject, &subject)
	steps := make([]string, len(subject.Evidence))
	for i, e := range subject.Evidence {
		steps[i] = e.Step
	}
	fmt.Fprintf(promptOut, "Approve task %s (%s), after step %d\nevidence: %s\nhash: %.*s\nApprove? [y/N] ",
		approval.TaskID, approval.ID, approval.Step, strings.Join(steps, ", "), minHashPrefix, approval.Hash)
	var answer string
	_, _ = fmt.Fscanln(promptIn, &answer)
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")
}

// requestChanges asks for the reviewed agent step to run again with feedback.
func requestChanges(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return usage(Usage(args[0]))
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "subject hash or a prefix of at least 12 characters")
	feedback := flags.String("feedback", "", "what the agent should change, or - to read stdin")
	file := flags.String("feedback-file", "", "file with the feedback, or - for stdin")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (*feedback == "") == (*file == "") {
		return usage(Usage(args[0]))
	}
	if *feedback == "-" {
		*feedback, *file = "", "-"
	}
	if *file != "" {
		data, err := ReadFeedback(*file)
		if err != nil {
			return usage(err.Error())
		}
		*feedback = data
	}
	if strings.TrimSpace(*feedback) == "" || len(*feedback) > tasks.MaxFeedbackBytes {
		return usage(fmt.Sprintf("feedback must not be empty and must be at most %d bytes", tasks.MaxFeedbackBytes))
	}
	approval, err := resolveApproval(ctx, c, args[1])
	if err != nil {
		return err
	}
	if err := checkHash(approval, *hash); err != nil {
		return err
	}
	response, err := c.Decide(ctx, approval.ID, client.DecisionRequest{
		Decision: client.DecisionRequestChanges, Hash: approval.Hash, Feedback: *feedback,
	})
	if err != nil {
		return err
	}
	return printJSON(response)
}

// ReadFeedback reads reviewer feedback from a file path or stdin ("-").
func ReadFeedback(path string) (string, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		input = f
	}
	data, err := io.ReadAll(io.LimitReader(input, int64(tasks.MaxFeedbackBytes+1+len(utf8BOM))))
	return string(bytes.TrimPrefix(data, utf8BOM)), err
}

// AdapterProbe is what doctor found out about an adapter. Its profiles share it.
type AdapterProbe struct {
	Version string
	Auth    string
}

func doctor(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	cfg, err := loadDoctorCatalog(ctx, deps.Adapters, c, args)
	if err != nil {
		return err
	}
	probes := make(map[string]AdapterProbe, len(cfg.Profiles))
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		line, err := DoctorProfileRow(ctx, deps, cfg, name, cfg.Profiles[name], probes)
		if err != nil {
			return fmt.Errorf("profile %s: %w", name, err)
		}
		if err := printJSON(line); err != nil {
			return err
		}
	}
	return nil
}

func loadDoctorCatalog(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) (workflows.Catalog, error) {
	if len(args) == 1 {
		return manifest.Load(args[0], adapters)
	}
	active, err := c.GetConfig(ctx)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return manifest.Parse(active.Data, adapters)
}

// DoctorProfileRow renders one profile diagnostic row for goworker doctor.
func DoctorProfileRow(ctx context.Context, deps Deps, cfg workflows.Catalog, name string, profile workflows.Profile, probes map[string]AdapterProbe) (map[string]string, error) {
	probe, ok := probes[profile.Adapter]
	if !ok {
		var err error
		probe, err = probeAdapter(ctx, deps, profile.Adapter, cfg.Executables[profile.Adapter])
		if err != nil {
			return nil, err
		}
		probes[profile.Adapter] = probe
	}
	line := map[string]string{
		"profile": name, "adapter": profile.Adapter, "version": probe.Version,
		"access": profile.Access, "network": strconv.FormatBool(profile.Network),
	}
	if probe.Auth != "" {
		line["auth"] = probe.Auth
	}
	var flags []string
	if fn := deps.Flags[profile.Adapter]; fn != nil {
		var err error
		flags, err = fn(profile.Access, profile.Network)
		if err != nil {
			return nil, err
		}
	}
	if warning := deps.Warnings[profile.Adapter]; warning != "" {
		line["warning"] = warning
	}
	line["flags"] = strings.Join(flags, " ")
	return line, nil
}

func probeAdapter(ctx context.Context, deps Deps, adapter, executable string) (AdapterProbe, error) {
	probe := AdapterProbe{Version: "built-in"}
	if entry, ok := deps.Registry.Lookup(adapter); ok && entry.Version != nil {
		version, err := entry.Version(ctx, executable)
		if err != nil {
			return AdapterProbe{}, err
		}
		probe.Version = version
	}
	if fn := deps.Auth[adapter]; fn != nil {
		probe.Auth = fn(ctx, executable)
	}
	return probe, nil
}

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }
