package cli

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// autonomyCommand turns the autonomy kill switch on or off.
func autonomyCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "pause":
		return answer(ctx)(c.PauseAutonomy(ctx, ""))
	case len(args) == 3 && args[0] == "pause" && args[1] == "--reason":
		return answer(ctx)(c.PauseAutonomy(ctx, args[2]))
	case len(args) == 1 && args[0] == "resume":
		return answer(ctx)(c.ResumeAutonomy(ctx))
	default:
		return usage(Usage("autonomy"))
	}
}
