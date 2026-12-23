package cli

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// autonomyCommand turns the autonomy kill switch on or off.
func autonomyCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "pause":
		return printResult(c.PauseAutonomy(ctx, ""))
	case len(args) == 3 && args[0] == "pause" && args[1] == "--reason":
		return printResult(c.PauseAutonomy(ctx, args[2]))
	case len(args) == 1 && args[0] == "resume":
		return printResult(c.ResumeAutonomy(ctx))
	default:
		return usage(Usage("autonomy"))
	}
}
