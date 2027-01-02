package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// usageReport prints what attempts consumed. The daemon defaults to 7 days
// and allows at most 90.
func usageReport(ctx context.Context, c *client.Client, args []string) error {
	flags := flag.NewFlagSet("usage", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	days := flags.Int("days", 0, "days to report")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *days < 0 {
		return usage(Usage("usage"))
	}
	report, err := c.Usage(ctx, *days)
	if err != nil {
		return err
	}
	return answer(ctx)(report, nil)
}

func limitsReport(ctx context.Context, c *client.Client, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("limits", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	refresh := flags.Bool("refresh", false, "refresh provider readings")
	asJSON := flags.Bool("json", false, "print JSON response")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return usage(Usage("limits"))
	}
	report, err := c.Limits(ctx, *refresh)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	_, err = io.WriteString(out, formatLimitsTable(report))
	return err
}

func formatLimitsTable(report client.LimitsReport) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "PROVIDER\tSTATE\tPLAN\tGROUP\tMINUTES\tUSED\tRESETS AT")
	for _, provider := range report.Providers {
		if len(provider.Windows) == 0 {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t-\t-\t-\t-\n", provider.ID, provider.State, dashEmpty(provider.Plan))
		}
		for _, window := range provider.Windows {
			reset := "-"
			if window.ResetsAt != nil {
				reset = window.ResetsAt.Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%.1f%%\t%s\n",
				provider.ID, provider.State, dashEmpty(provider.Plan), dashEmpty(window.Group), window.Minutes, window.UsedPercent, reset)
		}
	}
	_ = w.Flush()
	return b.String()
}

type modelCatalogReader interface {
	Models(context.Context, string, bool) (client.ModelsReport, error)
}

func modelsReport(ctx context.Context, c modelCatalogReader, args []string, out io.Writer) error {
	var id string
	var refresh, asJSON bool
	for _, arg := range args {
		switch arg {
		case "--refresh":
			refresh = true
		case "--json":
			asJSON = true
		case "codex", "claude", "antigravity", "fake":
			if id != "" {
				return usage(Usage("models"))
			}
			id = arg
		default:
			return usage(Usage("models"))
		}
	}
	report, err := c.Models(ctx, id, refresh)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "PROVIDER\tSTATE\tMODEL ID\tNAME")
	for _, provider := range report.Providers {
		if len(provider.Models) == 0 {
			_, _ = fmt.Fprintf(table, "%s\t%s\t-\t-\n", provider.ID, provider.State)
		}
		for _, model := range provider.Models {
			_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", provider.ID, provider.State, model.ID, model.Name)
		}
	}
	return table.Flush()
}
