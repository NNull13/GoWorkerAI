package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// deliverTask merges the work of a succeeded task into a local branch.
func deliverTask(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("deliver"))
	}
	flags := flag.NewFlagSet("deliver", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var req client.DeliverTaskRequest
	flags.StringVar(&req.Into, "into", "", "local branch that gets the work")
	flags.BoolVar(&req.KeepBranch, "keep-branch", false, "keep the task branch")
	flags.BoolVar(&req.DryRun, "dry-run", false, "only say whether the work merges")
	flags.StringVar(&req.ConfirmProtected, "confirm-protected", "", "repeat the name of a protected target branch")
	squash := flags.Bool("squash", false, "add the work as one commit")
	merge := flags.Bool("merge", false, "add a merge commit")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *squash && *merge {
		return usage(Usage("deliver"))
	}
	switch {
	case *squash:
		req.Method = workflows.IntegrateSquash
	case *merge:
		req.Method = workflows.IntegrateMerge
	}
	result, err := c.DeliverTask(ctx, args[0], req)
	if req.ConfirmProtected == "" && errors.Is(err, &client.APIError{Code: "RAIL_BLOCKED"}) && promptIsTTY() {
		result, err = deliverProtected(ctx, c, args[0], req)
	}
	if err != nil {
		return err
	}
	if req.DryRun && !outputOf(ctx).text && result.State == client.IntegrationPending {
		fmt.Fprintf(os.Stderr, "merges cleanly into %s; nothing was changed and the project check did not run\n", result.Into)
	}
	return answer(ctx)(result, nil)
}

// resolveConflict returns the conflicts of a task's delivery to the team.
func resolveConflict(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("resolve"))
	}
	flags := flag.NewFlagSet("resolve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var req client.ResolveConflictRequest
	flags.StringVar(&req.Into, "into", "", "local branch that the work conflicts with")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage(Usage("resolve"))
	}
	task, err := c.ResolveConflict(ctx, args[0], req)
	if err != nil {
		return err
	}
	if task.Deduplicated {
		fmt.Fprintf(os.Stderr, "task %s already resolves these conflicts\n", task.ID)
	}
	return answer(ctx)(task, nil)
}

// deliverProtected repeats a delivery that was refused because its target is
// protected, once the work merges and the person at the terminal typed the
// branch's name.
func deliverProtected(ctx context.Context, c *client.Client, id string, req client.DeliverTaskRequest) (client.Integration, error) {
	req.DryRun = true
	plan, err := c.DeliverTask(ctx, id, req)
	if err != nil || plan.State != client.IntegrationPending {
		return plan, err
	}
	if !confirmProtected(id, plan) {
		return client.Integration{}, ExitError{Code: 1, Message: "delivery not confirmed"}
	}
	req.DryRun, req.Into, req.ConfirmProtected = false, plan.Into, plan.Into
	return c.DeliverTask(ctx, id, req)
}

// confirmProtected asks for the name of the protected branch that gets the work.
func confirmProtected(id string, plan client.Integration) bool {
	tested := "The project check must pass on the merged work first."
	if plan.Untested {
		tested = "The project has no check: nothing was tested."
	}
	fmt.Fprintf(promptOut, "%s is a protected branch. %s\nType the branch name to deliver task %s into it: ", plan.Into, tested, id)
	answer, _ := bufio.NewReader(promptIn).ReadString('\n')
	return strings.TrimSpace(answer) == plan.Into
}

// printDelivery writes checkout hints to stderr so stdout stays machine-readable.
func printDelivery(ctx context.Context, adapters manifest.Adapters, c *client.Client, task client.Task) {
	if task.Delivery == nil {
		return
	}
	delivery := task.Delivery
	if done := task.Integration; done != nil && done.State == client.IntegrationDelivered {
		fmt.Fprintf(os.Stderr, "delivered into %s (commit %.7s)\n", done.Into, done.Commit)
		if !done.KeepBranch {
			return
		}
	}
	fmt.Fprintf(os.Stderr, "branch: %s (commit %.7s)\n", delivery.Branch, delivery.Commit)
	revision, err := c.GetConfig(ctx)
	if err != nil || revision.ID != task.Revision {
		return
	}
	cfg, err := manifest.Parse(revision.Data, adapters)
	if err != nil {
		return
	}
	if root := cfg.Projects[task.Project].Root; root != "" {
		fmt.Fprintf(os.Stderr, "checkout: git -C %s switch %s\n", ShellQuote(root), ShellQuote(delivery.Branch))
	}
}

// ShellQuote quotes s for a POSIX shell only when it needs quoting.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
