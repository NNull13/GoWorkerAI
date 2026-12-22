package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// Deps supplies composition-root wiring to the operator CLI without importing
// concrete agent adapters into internal/cli.
type Deps struct {
	Registry *agents.Registry
	Adapters manifest.Adapters
	Auth     map[string]func(ctx context.Context, executable string) string
	Flags    map[string]func(access string, network bool) ([]string, error)
	Warnings map[string]string
}

// Run dispatches one operator CLI command. globals holds the global flags the
// user passed, rendered for shell reuse, so printed hints reach the same daemon.
func Run(ctx context.Context, deps Deps, c *client.Client, args []string, globals string) error {
	switch args[0] {
	case "init":
		return InitCommand(ctx, args[1:])
	case "config":
		return configCommand(ctx, deps.Adapters, c, args[1:])
	case "submit":
		return submit(ctx, c, args[1:])
	case "resubmit":
		return resubmit(ctx, c, args[1:])
	case "doctor":
		if len(args) > 2 {
			return usage("usage: goworker doctor [FILE]")
		}
		return doctor(ctx, deps, c, args[1:])
	case "list", "status", "cancel", "resume", "approvals":
		return control(ctx, deps.Adapters, c, args, globals)
	case "handle":
		return handleTask(ctx, c, args[1:])
	case "approve", "reject":
		return decide(ctx, c, args)
	case "request-changes":
		return requestChanges(ctx, c, args)
	case "recover":
		return recoverCommand(ctx, c, args[1:])
	case "usage":
		return usageReport(ctx, c, args[1:])
	case "report":
		return reportCommand(ctx, c, args[1:])
	case "team":
		return TeamCommand(ctx, c, args[1:], os.Stdout)
	case "triggers":
		return triggersCommand(ctx, c, args[1:])
	case "storage":
		return storageCommand(ctx, c, args[1:])
	case "watch":
		if len(args) != 2 {
			return usage("usage: goworker watch TASK")
		}
		return watch(ctx, deps.Adapters, c, args[1])
	default:
		return usage("unknown command: " + args[0])
	}
}

// ConfigCommand runs goworker config validate|apply|show.
func ConfigCommand(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	return configCommand(ctx, adapters, c, args)
}

func configCommand(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	if len(args) == 1 && args[0] == "show" {
		rev, err := c.GetConfig(ctx)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)})
	}
	if len(args) < 2 || (args[0] != "apply" && args[0] != "validate") {
		return usage("usage: goworker config validate FILE [--json] | apply FILE --expect REV|none|current [--yes] | show")
	}
	payload, err := manifest.LoadSnapshot(args[1], adapters)
	if err != nil {
		return usage(err.Error())
	}
	catalog, err := manifest.Parse(payload, adapters)
	if err != nil {
		return usage(err.Error())
	}
	warnings := manifest.Warnings(catalog)
	if args[0] == "validate" {
		withRails := len(args) == 3 && args[2] == "--json"
		if len(args) != 2 && !withRails {
			return usage("usage: goworker config validate FILE [--json]")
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
	expect := flags.String("expect", "", "expected revision or none")
	yes := flags.Bool("yes", false, "confirm reviewed authority changes")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *expect == "" {
		return usage("usage: goworker config apply FILE --expect REV|none|current [--yes]")
	}
	printWarnings(warnings)
	if *expect == "current" {
		if *expect, err = currentRevision(ctx, c); err != nil {
			return err
		}
		AfterCurrentRevision()
	}
	rev, err := c.PublishConfig(ctx, client.PublishConfigRequest{
		Config: json.RawMessage(payload), Expected: *expect, Confirm: *yes,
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

// currentRevision returns the active revision ID, or "none" when nothing is
// active. The daemon still compares it atomically at publish time.
// CurrentRevision returns the active revision ID, or "none" if unset.
func CurrentRevision(ctx context.Context, c *client.Client) (string, error) {
	return currentRevision(ctx, c)
}

func currentRevision(ctx context.Context, c *client.Client) (string, error) {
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
		return usage("usage: goworker submit WORKFLOW --project ID --input FILE|- [--key KEY]")
	}
	flags := flag.NewFlagSet("submit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	project := flags.String("project", "", "project ID")
	input := flags.String("input", "", "JSON input file or - for stdin")
	key := flags.String("key", "", "idempotency key")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *project == "" {
		return usage("usage: goworker submit WORKFLOW --project ID --input FILE|- [--key KEY]")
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
		Workflow: args[0], Project: *project, Inputs: json.RawMessage(data), Key: *key,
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

func handleTask(ctx context.Context, c *client.Client, args []string) error {
	const hint = `usage: goworker handle TASK --note "..."`
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(hint)
	}
	flags := flag.NewFlagSet("handle", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	note := flags.String("note", "", "why the task needs no further action")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || strings.TrimSpace(*note) == "" {
		return usage(hint)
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

func resubmit(ctx context.Context, c *client.Client, args []string) error {
	const hint = "usage: goworker resubmit TASK [--cancel]"
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(hint)
	}
	flags := flag.NewFlagSet("resubmit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cancel := flags.Bool("cancel", false, "cancel a quota-paused task first")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage(hint)
	}
	source, err := c.GetTask(ctx, args[0])
	if err != nil {
		return err
	}
	switch source.Status {
	case client.TaskPausedQuota:
		if !*cancel {
			return fmt.Errorf("task %s is paused_quota; use --cancel to cancel it before resubmitting", source.ID)
		}
		accepted, err := c.CancelTask(ctx, source.ID)
		if err != nil {
			return fmt.Errorf("cancel source task: %w", err)
		}
		if !accepted.Accepted {
			return fmt.Errorf("cancel source task: cancellation was not accepted")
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
		return fmt.Errorf("task %s is %s; resubmit requires a terminal or quota-paused task", source.ID, source.Status)
	}
	task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{
		Workflow: source.Workflow, Project: source.Project, Inputs: source.Inputs,
	})
	if err != nil {
		return err
	}
	return printJSON(task)
}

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
	data, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit || !json.Valid(data) {
		return nil, fmt.Errorf("input must be valid JSON of at most %d bytes", limit)
	}
	return data, nil
}

func control(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string, globals string) error {
	var response any
	var err error
	switch {
	case args[0] == "list" && (len(args) == 1 || len(args) == 2 && args[1] == "--all"):
		var list []client.Task
		list, err = c.ListTasks(ctx)
		response = visibleTasks(list, len(args) == 2)
	case args[0] == "status" && len(args) == 1:
		response, err = c.Hub(ctx)
	case args[0] == "status" && len(args) == 2:
		task, err := c.GetTask(ctx, args[1])
		if err != nil {
			return err
		}
		printDelivery(ctx, adapters, c, task)
		return printJSON(task)
	case args[0] == "cancel" && len(args) == 2:
		response, err = c.CancelTask(ctx, args[1])
	case args[0] == "resume" && len(args) == 1:
		response, err = c.Resume(ctx)
	case args[0] == "resume" && len(args) == 2 && args[1] == "--force":
		response, err = c.ResumeForce(ctx)
	case args[0] == "approvals" && len(args) == 2 && args[1] == "list":
		response, err = c.ListApprovals(ctx)
	case args[0] == "approvals" && len(args) == 3 && args[1] == "show":
		var approval client.Approval
		approval, err = c.GetApproval(ctx, args[2])
		if err == nil && approval.State == client.ApprovalPending {
			printDecisionHints(os.Stderr, approval, globals)
		}
		response = approval
	default:
		return usage("invalid arguments for " + args[0])
	}
	if err != nil {
		return err
	}
	return printJSON(response)
}

// printDecisionHints writes the exact decision commands for a pending approval.
// It writes to w (stderr) so the JSON on stdout stays machine-readable.
// globals is inserted after "goworker" and is empty or ends with a space.
// PrintDecisionHints prints copy-pasteable approval/reject/changes commands.
func PrintDecisionHints(w io.Writer, a client.Approval, globals string) {
	printDecisionHints(w, a, globals)
}

func printDecisionHints(w io.Writer, a client.Approval, globals string) {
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
		return usage("usage: goworker approve ID --hash HASH | reject ID --reason REASON")
	}
	approve := args[0] == "approve"
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "complete subject hash")
	reason := flags.String("reason", "", "decision reason")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (approve && *hash == "") || (!approve && *reason == "") {
		return usage("usage: goworker approve ID --hash HASH | reject ID --reason REASON")
	}
	if !approve {
		approval, err := c.GetApproval(ctx, args[1])
		if err != nil {
			return err
		}
		*hash = approval.Hash
	}
	response, err := c.DecideApproval(ctx, args[1], client.DecideApprovalRequest{
		Approve: approve, Hash: *hash, Reason: *reason,
	})
	if err != nil {
		return err
	}
	return printJSON(response)
}

const requestChangesUsage = "usage: goworker request-changes ID --hash HASH --feedback TEXT | --feedback-file FILE|-"

// requestChanges asks for the reviewed agent step to run again with feedback.
func requestChanges(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return usage(requestChangesUsage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "complete subject hash")
	feedback := flags.String("feedback", "", "what the agent should change")
	file := flags.String("feedback-file", "", "file with the feedback, or - for stdin")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *hash == "" || (*feedback == "") == (*file == "") {
		return usage(requestChangesUsage)
	}
	if *file != "" {
		data, err := readFeedback(*file)
		if err != nil {
			return usage(err.Error())
		}
		*feedback = data
	}
	if strings.TrimSpace(*feedback) == "" || len(*feedback) > tasks.MaxFeedbackBytes {
		return usage(fmt.Sprintf("feedback must not be empty and must be at most %d bytes", tasks.MaxFeedbackBytes))
	}
	response, err := c.Decide(ctx, args[1], client.DecisionRequest{
		Decision: client.DecisionRequestChanges, Hash: *hash, Feedback: *feedback,
	})
	if err != nil {
		return err
	}
	return printJSON(response)
}

// ReadFeedback reads reviewer feedback from a file path or stdin ("-").
func ReadFeedback(path string) (string, error) { return readFeedback(path) }

func readFeedback(path string) (string, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		input = f
	}
	data, err := io.ReadAll(io.LimitReader(input, tasks.MaxFeedbackBytes+1))
	return string(data), err
}

type adapterProbe struct {
	Version string
	Auth    string
}

func doctor(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	cfg, err := loadDoctorCatalog(ctx, deps.Adapters, c, args)
	if err != nil {
		return err
	}
	probes := make(map[string]adapterProbe, len(cfg.Profiles))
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

// AdapterProbe caches per-adapter doctor probe results across profiles.
type AdapterProbe = adapterProbe

// DoctorProfileRow renders one profile diagnostic row for goworker doctor.
func DoctorProfileRow(ctx context.Context, deps Deps, cfg workflows.Catalog, name string, profile workflows.Profile, probes map[string]adapterProbe) (map[string]string, error) {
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

func probeAdapter(ctx context.Context, deps Deps, adapter, executable string) (adapterProbe, error) {
	probe := adapterProbe{Version: "built-in"}
	if entry, ok := deps.Registry.Lookup(adapter); ok && entry.Version != nil {
		version, err := entry.Version(ctx, executable)
		if err != nil {
			return adapterProbe{}, err
		}
		probe.Version = version
	}
	if fn := deps.Auth[adapter]; fn != nil {
		probe.Auth = fn(ctx, executable)
	}
	return probe, nil
}

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }
