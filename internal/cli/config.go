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
	"github.com/NNull13/GoWorkerAI/v2/internal/cli/preview"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest/compare"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// ConfigCommand runs goworker config validate|try|diff|apply|show|set.
func ConfigCommand(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string) error {
	if len(args) > 0 && args[0] == "set" {
		return setConfig(ctx, adapters, c, args[1:])
	}
	if len(args) == 1 && args[0] == "show" {
		rev, err := c.GetConfig(ctx)
		if err != nil {
			return err
		}
		return answer(ctx)(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)}, nil)
	}
	if len(args) < 2 || !slices.Contains([]string{"validate", "try", "diff", "apply"}, args[0]) {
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
		return validateConfig(ctx, payload, catalog, args[2:])
	case "diff":
		return diffConfig(ctx, c, payload, catalog, args[2:])
	default:
		return applyConfig(ctx, c, payload, catalog, args[2:])
	}
}

func validateConfig(ctx context.Context, payload []byte, catalog workflows.Catalog, args []string) error {
	withRails := len(args) == 1 && args[0] == "--json"
	if len(args) != 0 && !withRails {
		return usage(Usage("config"))
	}
	repeated, err := compare.Repeated(payload)
	if err != nil {
		return err
	}
	warnings := slices.Concat(manifest.Warnings(catalog), repeated)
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
	return publish(ctx, c, publication{payload: payload, catalog: catalog, expect: *expect, repin: *repin, confirm: *yes})
}

// publication is a configuration to publish.
type publication struct {
	payload []byte
	catalog workflows.Catalog
	// expect is the revision that it replaces: an ID, none or current.
	expect         string
	repin, confirm bool
	// done says what it changes, for a person, and known are the warnings that the
	// published configuration already has.
	done  string
	known []string
}

// publish shows what a configuration changes and publishes it. At the terminal
// it asks before it lets run what could not before.
func publish(ctx context.Context, c *client.Client, p publication) error {
	warnings, err := newWarnings(ctx, c, p)
	if err != nil {
		return err
	}
	printWarnings(warnings)
	shown, err := showPreview(ctx, c, p.payload, p.repin)
	if err != nil {
		return err
	}
	if p.expect == "current" {
		// What was shown is what is published, or the daemon refuses.
		if p.expect = shown.Active; p.expect == "" {
			if p.expect, err = CurrentRevision(ctx, c); err != nil {
				return err
			}
		}
		AfterCurrentRevision()
	}
	req := client.PublishConfigRequest{Config: p.payload, Expected: p.expect, Confirm: p.confirm, Repin: p.repin}
	rev, err := c.PublishConfig(ctx, req)
	if failure, ok := errors.AsType[*client.APIError](err); ok && failure.Code == "AUTHORITY_CONFIRMATION" && promptIsTTY() {
		if !confirmAuthority(failure, shown, p.repin) {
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
	message := p.done + "Published the configuration " + rev.ID + ".\n"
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

// configDiff is what config diff answers to a program.
type configDiff struct {
	client.ConfigPreview
	Warnings []string `json:"warnings"`
}

// diffConfig shows what publishing the configuration would change.
func diffConfig(ctx context.Context, c *client.Client, payload []byte, catalog workflows.Catalog, args []string) error {
	if len(args) != 0 {
		return usage(Usage("config"))
	}
	return showChanges(ctx, c, publication{payload: payload, catalog: catalog})
}

// showChanges shows what a publication would change, and publishes nothing.
func showChanges(ctx context.Context, c *client.Client, p publication) error {
	changes, err := c.PreviewConfig(ctx, client.PreviewConfigRequest{Config: p.payload})
	if errors.Is(err, client.ErrNotOffered) {
		return errors.New("the daemon that is running cannot compare configurations: restart it with this version of goworker")
	}
	if err != nil {
		return err
	}
	warnings, err := newWarnings(ctx, c, p)
	if err != nil {
		return err
	}
	printWarnings(warnings)
	return say(ctx, configDiff{changes, append([]string{}, warnings...)}, preview.Text(changes, false))
}

// newWarnings are the warnings about a publication, without the known ones.
func newWarnings(ctx context.Context, c *client.Client, p publication) ([]string, error) {
	repeated, err := compare.Repeated(p.payload)
	warnings := slices.Concat(manifest.Warnings(p.catalog), repeated, stranded(ctx, c, p.catalog))
	return slices.DeleteFunc(warnings, func(warning string) bool { return slices.Contains(p.known, warning) }), err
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

// showPreview tells the person at the terminal what the publication changes. The
// preview is empty when the daemon is too old to give one.
func showPreview(ctx context.Context, c *client.Client, payload []byte, repin bool) (client.ConfigPreview, error) {
	changes, err := c.PreviewConfig(ctx, client.PreviewConfigRequest{Config: payload})
	switch {
	case errors.Is(err, client.ErrNotOffered):
		printWarnings([]string{"the daemon that is running cannot show what changes: restart it with this version of goworker"})
		return client.ConfigPreview{}, nil
	case err != nil:
		return client.ConfigPreview{}, err
	case outputOf(ctx).text || promptIsTTY():
		fmt.Fprintln(promptOut, preview.Text(changes, repin))
	}
	return changes, nil
}

// confirmAuthority asks the person at the terminal to accept what a
// configuration lets run that the published one does not. It says what that is,
// unless the preview just did.
func confirmAuthority(failure *client.APIError, shown client.ConfigPreview, repin bool) bool {
	if !slices.Equal(failure.Changes, shown.Authority) {
		fmt.Fprintln(promptOut, "This configuration changes what may run:")
		for _, change := range failure.Changes {
			fmt.Fprintln(promptOut, "  "+preview.Authority(change))
		}
	}
	if len(failure.Stops) > 0 && !slices.Equal(failure.Stops, shown.Stops) {
		fmt.Fprintln(promptOut, preview.Stops(failure.Stops, repin))
	}
	fmt.Fprint(promptOut, "Publish it? [y/N] ")
	answer, _ := bufio.NewReader(promptIn).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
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
