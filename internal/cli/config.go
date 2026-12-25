package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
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
		return applyConfig(ctx, c, payload, manifest.Warnings(catalog), args[2:])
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

func applyConfig(ctx context.Context, c *client.Client, payload []byte, warnings, args []string) error {
	flags := flag.NewFlagSet("config apply", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	expect := flags.String("expect", "current", "expected revision, none or current")
	yes := flags.Bool("yes", false, "confirm reviewed authority changes")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *expect == "" {
		return usage(Usage("config"))
	}
	printWarnings(warnings)
	if *expect == "current" {
		current, err := CurrentRevision(ctx, c)
		if err != nil {
			return err
		}
		*expect = current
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
	return say(ctx, result, "Published the configuration "+rev.ID+".\n")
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
