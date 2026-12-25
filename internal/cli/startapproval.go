package cli

import (
	"context"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// startApproval turns on or off the approval of the new tasks before they start.
func startApproval(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 || args[0] != "on" && args[0] != "off" {
		return usage(Usage("start-approval"))
	}
	return answer(ctx)(c.SetStartApproval(ctx, args[0] == "on"))
}

// decideStart answers ref when it is a task that waits for the approval of its
// start, and reports whether it did. Such a task has no change to read yet, so
// approving it needs no hash.
func decideStart(ctx context.Context, c *client.Client, ref string, approve bool, reason string) (bool, error) {
	if strings.HasPrefix(ref, approvalIDPrefix) {
		return false, nil
	}
	task, err := c.GetTask(ctx, ref)
	if err != nil {
		return false, err
	}
	if task.Status != client.TaskPaused || task.Reason != client.PauseStartApproval {
		return false, nil
	}
	decision := client.DecisionReject
	if approve {
		decision = client.DecisionApprove
	}
	return true, answer(ctx)(c.DecideStart(ctx, ref, client.StartDecisionRequest{Decision: decision, Reason: reason}))
}
