package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// ConfigCommand runs goworker config validate|apply|show.
func ConfigCommand(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	if len(args) == 1 && args[0] == "show" {
		rev, err := c.GetConfig(ctx)
		if err != nil {
			return err
		}
		return answer(ctx)(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)}, nil)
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
	switch args[0] {
	case "try":
		return tryDecision(ctx, catalog, args[2:])
	case "validate":
		return validateConfig(ctx, catalog, args[2:])
	default:
		return applyConfig(ctx, c, payload, catalog, args[2:])
	}
}

func validateConfig(ctx context.Context, catalog workflows.Catalog, args []string) error {
	withRails := len(args) == 1 && args[0] == "--json"
	if len(args) != 0 && !withRails {
		return usage(Usage("config"))
	}
	warnings := manifest.Warnings(catalog)
	printWarnings(warnings)
	result := map[string]any{"valid": true}
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	if withRails {
		result["rails"] = effectiveRails(catalog)
		return printJSON(result)
	}
	return say(ctx, result, "The configuration is valid.\n")
}

func applyConfig(ctx context.Context, c *client.Client, payload []byte, catalog workflows.Catalog, args []string) error {
	flags := flag.NewFlagSet("config apply", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	expect := flags.String("expect", "current", "expected revision, none or current")
	repin := flags.Bool("repin", false, "move affected tasks to this revision")
	yes := flags.Bool("yes", false, "confirm reviewed authority changes")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *expect == "" {
		return usage(Usage("config"))
	}
	warnings := append(manifest.Warnings(catalog), stranded(ctx, c, catalog)...)
	printWarnings(warnings)
	if *expect == "current" {
		current, err := CurrentRevision(ctx, c)
		if err != nil {
			return err
		}
		*expect = current
		AfterCurrentRevision()
	}
	req := client.PublishConfigRequest{Config: payload, Expected: *expect, Confirm: *yes, Repin: *repin}
	rev, err := c.PublishConfig(ctx, req)
	if failure, ok := errors.AsType[*client.APIError](err); ok && failure.Code == "AUTHORITY_CONFIRMATION" && promptIsTTY() {
		if !confirmAuthority(failure) {
			return ExitError{Code: 1, Message: "configuration not published"}
		}
		req.Confirm = true
		rev, err = c.PublishConfig(ctx, req)
	}
	if err != nil {
		return err
	}
	result := map[string]any{"revision": rev.ID}
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	message := "Published the configuration " + rev.ID + ".\n"
	if len(rev.Repinned) > 0 {
		result["repinned"] = rev.Repinned
		message += "Repinned tasks: " + strings.Join(rev.Repinned, ", ") + "\n"
	}
	if len(rev.RepinConflicts) > 0 {
		result["repin_conflicts"] = rev.RepinConflicts
		var lines strings.Builder
		for _, id := range slices.Sorted(maps.Keys(rev.RepinConflicts)) {
			fmt.Fprintf(&lines, "Could not repin %s: %s\n", id, rev.RepinConflicts[id])
		}
		message += lines.String()
	}
	return say(ctx, result, message)
}

// stranded warns about the unfinished tasks whose workflow the configuration
// does not have: they pause, and even a repin has nothing to continue with.
func stranded(ctx context.Context, c *client.Client, next workflows.Catalog) []string {
	page, err := c.ListTasks(ctx, client.ListTasksOptions{Limit: 1})
	if err != nil {
		return nil // Publishing meets the same problem and reports it.
	}
	var ids []string
	for _, task := range page.Tasks {
		// A branch goes with the task that opened it.
		if _, found := next.Workflows[task.Workflow]; !found && !task.Status.Terminal() && !tasks.IsParallelWorkflow(task.Workflow) {
			ids = append(ids, task.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return []string{"these tasks are not finished and cannot go on without their workflow: " + strings.Join(ids, ", ") + "; to keep them, publish it again and run goworker repin TASK when they pause"}
}

// confirmAuthority shows what a configuration lets run that the published one
// does not, and asks the person at the terminal to accept it.
func confirmAuthority(failure *client.APIError) bool {
	fmt.Fprintln(promptOut, "This configuration changes what may run:")
	for _, change := range failure.Changes {
		fmt.Fprintln(promptOut, "  "+authorityWords(change))
	}
	if len(failure.Stops) > 0 {
		fmt.Fprintf(promptOut, "These tasks stop before their next changed step unless moved with --repin or goworker repin TASK: %s\n", strings.Join(failure.Stops, ", "))
	}
	fmt.Fprint(promptOut, "Publish it? [y/N] ")
	answer, _ := bufio.NewReader(promptIn).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}

// authorityWords says in words what a code of Changes stands for.
func authorityWords(change string) string {
	kind, name, _ := strings.Cut(change, "/")
	switch kind {
	case "dispatch":
		if project, ok := strings.CutPrefix(name, "project/"); ok {
			return "project " + project + ": more tasks at once (max_parallel)"
		}
		return "more tasks at once (max_slots)"
	case "project":
		return "project " + name + ": its folder or its commands"
	case "profile":
		return "profile " + name + ": its agent tool or what it may do"
	case "workflow":
		workflow, project, _ := strings.Cut(name, "/")
		return "flow " + workflow + " in project " + project + ": its steps or who does them"
	case "trigger":
		return "trigger " + name + ": what starts work by itself"
	case "rails":
		scope := strings.SplitN(name, "/", 3)
		if len(scope) < 3 {
			return change
		}
		return "flow " + scope[0] + " in project " + scope[1] + ": the rule " + scope[2] + " allows more"
	case "webhooks":
		return "webhooks: who can reach them (" + name + ")"
	}
	return change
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
