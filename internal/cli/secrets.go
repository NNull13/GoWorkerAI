package cli

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// secretsCommand names or sets what the tools of the agents sign in with.
func secretsCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.Secrets(ctx))
	case len(args) == 2 && args[0] == "set":
		value, err := readPassword("Value of " + args[1])
		if err != nil {
			return usage(err.Error())
		}
		return answer(ctx)(c.SetSecret(ctx, args[1], value))
	default:
		return usage(Usage("secrets"))
	}
}
