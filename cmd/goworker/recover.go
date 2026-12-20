package main

import (
	"context"

	"github.com/NNull13/GoWorkerAI/client"
)

func recoverCommand(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 || args[1] == "" {
		return usage("usage: goworker recover show|discard|keep|retry TASK")
	}
	if args[0] == "show" {
		result, err := c.Recovery(ctx, args[1])
		if err != nil {
			return err
		}
		return printJSON(result)
	}
	switch args[0] {
	case "discard", "keep", "retry":
	default:
		return usage("usage: goworker recover show|discard|keep|retry TASK")
	}
	result, err := c.Recover(ctx, args[1], args[0])
	if err != nil {
		return err
	}
	return printJSON(result)
}
