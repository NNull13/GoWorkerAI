package main

import (
	"context"
	"flag"
	"io"

	"github.com/NNull13/GoWorkerAI/client"
)

const usageSyntax = "usage: goworker usage [--days N]"

// usageReport prints what attempts consumed. The daemon defaults to 7 days
// and allows at most 90.
func usageReport(ctx context.Context, c *client.Client, args []string) error {
	flags := flag.NewFlagSet("usage", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	days := flags.Int("days", 0, "days to report")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *days < 0 {
		return usage(usageSyntax)
	}
	report, err := c.Usage(ctx, *days)
	if err != nil {
		return err
	}
	return printJSON(report)
}
