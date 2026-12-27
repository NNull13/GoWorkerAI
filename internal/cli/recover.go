package cli

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func recoverCommand(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 || args[1] == "" {
		return usage(Usage("recover"))
	}
	if args[0] == "show" {
		result, err := c.Recovery(ctx, args[1])
		if err != nil {
			return err
		}
		return answer(ctx)(result, nil)
	}
	switch args[0] {
	case "discard", "keep", "retry":
	default:
		return usage(Usage("recover"))
	}
	result, err := c.Recover(ctx, args[1], args[0])
	if err != nil {
		return err
	}
	return answer(ctx)(result, nil)
}
