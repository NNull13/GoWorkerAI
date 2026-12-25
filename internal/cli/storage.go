package cli

import (
	"context"
	"flag"
	"io"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func storageCommand(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 {
		return usage(Usage("storage"))
	}
	switch args[0] {
	case "stats":
		if len(args) != 1 {
			return usage(Usage("storage"))
		}
		stats, err := c.StorageStats(ctx)
		if err != nil {
			return err
		}
		return answer(ctx)(stats, nil)
	case "prune":
		return storagePrune(ctx, c, args[1:])
	default:
		return usage(Usage("storage"))
	}
}

func storagePrune(ctx context.Context, c *client.Client, args []string) error {
	flags := flag.NewFlagSet("storage prune", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	olderThan := flags.String("older-than", "", "remove eligible files older than this duration (e.g. 720h)")
	maxBytes := flags.Int64("max-bytes", 0, "remove oldest eligible files until total bytes do not exceed N")
	dryRun := flags.Bool("dry-run", false, "report files that would be removed without deleting them")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *maxBytes < 0 {
		return usage(Usage("storage"))
	}
	if *olderThan != "" {
		d, err := time.ParseDuration(*olderThan)
		if err != nil || d < 0 {
			return usage(Usage("storage"))
		}
	}
	result, err := c.PruneStorage(ctx, client.PruneRequest{
		OlderThan: *olderThan,
		MaxBytes:  *maxBytes,
		DryRun:    *dryRun,
	})
	if err != nil {
		return err
	}
	return answer(ctx)(result, nil)
}
