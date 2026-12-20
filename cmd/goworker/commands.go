package main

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
	"github.com/NNull13/GoWorkerAI/internal/agents/antigravity"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// runCommand dispatches one CLI command. globals holds the global flags the
// user passed, rendered for shell reuse, so printed hints reach the same daemon.
func runCommand(ctx context.Context, c *client.Client, args []string, globals string) error {
	switch args[0] {
	case "init":
		return initCommand(ctx, args[1:])
	case "agent":
		return agentCommand(ctx, args[1:])
	case "config":
		return configCommand(ctx, c, args[1:])
	case "submit":
		return submit(ctx, c, args[1:])
	case "doctor":
		if len(args) > 2 {
			return usage("usage: goworker doctor [FILE]")
		}
		return doctor(ctx, c, args[1:])
	case "list", "status", "cancel", "resume", "approvals":
		return control(ctx, c, args, globals)
	case "approve", "reject":
		return decide(ctx, c, args)
	case "request-changes":
		return requestChanges(ctx, c, args)
	case "recover":
		return recoverCommand(ctx, c, args[1:])
	case "usage":
		return usageReport(ctx, c, args[1:])
	case "team":
		return teamCommand(ctx, c, args[1:], os.Stdout)
	case "storage":
		return storageCommand(ctx, c, args[1:])
	case "watch":
		if len(args) != 2 {
			return usage("usage: goworker watch TASK")
		}
		return watch(ctx, c, args[1])
	default:
		return usage("unknown command: " + args[0])
	}
}

func configCommand(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 1 && args[0] == "show" {
		rev, err := c.GetConfig(ctx)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)})
	}
	if len(args) < 2 || (args[0] != "apply" && args[0] != "validate") {
		return usage("usage: goworker config validate FILE | apply FILE --expect REV|none|current [--yes] | show")
	}
	payload, err := manifest.LoadSnapshot(args[1], manifestAdapters())
	if err != nil {
		return usage(err.Error())
	}
	catalog, err := manifest.Parse(payload, manifestAdapters())
	if err != nil {
		return usage(err.Error())
	}
	warnings := manifest.Warnings(catalog)
	if args[0] == "validate" {
		if len(args) != 2 {
			return usage("usage: goworker config validate FILE")
		}
		printWarnings(warnings)
		result := map[string]any{"valid": true}
		if len(warnings) > 0 {
			result["warnings"] = warnings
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
		afterCurrentRevision()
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

func printWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
}

// afterCurrentRevision is a test seam called between reading the current
// revision and publishing against it.
var afterCurrentRevision = func() {}

// codeNotFound is the API error code for a missing task, approval or
// configuration.
const codeNotFound = "NOT_FOUND"

// currentRevision returns the active revision ID, or "none" when nothing is
// active. The daemon still compares it atomically at publish time.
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

func control(ctx context.Context, c *client.Client, args []string, globals string) error {
	var response any
	var err error
	switch {
	case args[0] == "list" && len(args) == 1:
		response, err = c.ListTasks(ctx)
	case args[0] == "status" && len(args) == 2:
		task, err := c.GetTask(ctx, args[1])
		if err != nil {
			return err
		}
		printDelivery(ctx, c, task)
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

// shellQuote quotes s for a POSIX shell only when it needs quoting.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// printDelivery writes checkout hints to stderr so stdout stays machine-readable.
func printDelivery(ctx context.Context, c *client.Client, task client.Task) {
	if task.Delivery == nil {
		return
	}
	delivery := task.Delivery
	fmt.Fprintf(os.Stderr, "branch: %s (commit %.7s)\n", delivery.Branch, delivery.Commit)
	revision, err := c.GetConfig(ctx)
	if err != nil || revision.ID != task.Revision {
		return
	}
	cfg, err := manifest.Parse(revision.Data, manifestAdapters())
	if err != nil {
		return
	}
	if root := cfg.Projects[task.Project].Root; root != "" {
		fmt.Fprintf(os.Stderr, "checkout: git -C %s switch %s\n", shellQuote(root), shellQuote(delivery.Branch))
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
	version string
	auth    string
}

func doctor(ctx context.Context, c *client.Client, args []string) error {
	cfg, err := loadDoctorCatalog(ctx, c, args)
	if err != nil {
		return err
	}
	registry := newRegistry()
	probes := make(map[string]adapterProbe, len(cfg.Profiles))
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		line, err := doctorProfileRow(ctx, registry, cfg, name, cfg.Profiles[name], probes)
		if err != nil {
			return fmt.Errorf("profile %s: %w", name, err)
		}
		if err := printJSON(line); err != nil {
			return err
		}
	}
	return nil
}

func loadDoctorCatalog(ctx context.Context, c *client.Client, args []string) (workflows.Catalog, error) {
	if len(args) == 1 {
		return manifest.Load(args[0], manifestAdapters())
	}
	active, err := c.GetConfig(ctx)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return manifest.Parse(active.Data, manifestAdapters())
}

func doctorProfileRow(ctx context.Context, registry *agents.Registry, cfg workflows.Catalog, name string, profile workflows.Profile, probes map[string]adapterProbe) (map[string]string, error) {
	probe, ok := probes[profile.Adapter]
	if !ok {
		var err error
		probe, err = probeAdapter(ctx, registry, profile.Adapter, cfg.Executables[profile.Adapter])
		if err != nil {
			return nil, err
		}
		probes[profile.Adapter] = probe
	}
	line := map[string]string{
		"profile": name, "adapter": profile.Adapter, "version": probe.version,
		"access": profile.Access, "network": strconv.FormatBool(profile.Network),
	}
	if probe.auth != "" {
		line["auth"] = probe.auth
	}
	var flags []string
	var err error
	switch profile.Adapter {
	case agents.Codex:
		flags, err = codex.Flags(profile.Access, profile.Network)
	case claude.Name:
		flags, err = claude.Flags(profile.Access, profile.Network)
	case antigravity.Name:
		flags, err = antigravity.Flags(profile.Access, profile.Network)
		line["warning"] = "Sandbox permits reading keychain files; Antigravity CLI state is shared across runs"
	}
	if err != nil {
		return nil, err
	}
	line["flags"] = strings.Join(flags, " ")
	return line, nil
}

func probeAdapter(ctx context.Context, registry *agents.Registry, adapter, executable string) (adapterProbe, error) {
	probe := adapterProbe{version: "built-in"}
	if entry, ok := registry.Lookup(adapter); ok && entry.Version != nil {
		version, err := entry.Version(ctx, executable)
		if err != nil {
			return adapterProbe{}, err
		}
		probe.version = version
	}
	switch adapter {
	case agents.Codex:
		probe.auth = codexAuth(ctx, executable)
	case claude.Name:
		probe.auth = claudeAuth(ctx, executable)
	}
	return probe, nil
}

// codexAuth reports the login state without spending tokens. A failed probe
// is not a failed doctor run: the state is "unknown" with the reason.
func codexAuth(ctx context.Context, executable string) string {
	state, err := codex.Auth(ctx, executable)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return state
}

// claudeAuth reports the sign-in state of the Claude CLI without the account.
// A failed probe is not a failed doctor run: the state is "unknown" with the
// reason.
func claudeAuth(ctx context.Context, executable string) string {
	state, err := claude.AuthStatus(ctx, executable)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return state
}

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }
