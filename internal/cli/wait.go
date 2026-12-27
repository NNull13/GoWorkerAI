package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// exitWaitTimeout is the exit code of a wait that ran out of time.
const exitWaitTimeout = 14

// waitCommand blocks until the named tasks end (or need a person) and prints
// one JSON line per task.
func waitCommand(ctx context.Context, c *client.Client, args []string) error {
	split := slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-") })
	if split < 0 {
		split = len(args)
	}
	ids := args[:split]
	flags := flag.NewFlagSet("wait", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	until := flags.String("until", string(client.WaitTerminal), "terminal or attention")
	anyTask := flags.Bool("any", false, "end when one task meets the condition")
	allTasks := flags.Bool("all", false, "end when every task meets the condition (default)")
	timeout := flags.Duration("timeout", 0, "give up after this long")
	if err := flags.Parse(args[split:]); err != nil || flags.NArg() != 0 || len(ids) == 0 ||
		!client.WaitUntil(*until).Valid() || *anyTask && *allTasks || *timeout < 0 {
		return usage(Usage("wait"))
	}
	waits, timedOut, err := c.WaitTasks(ctx, ids, client.WaitOptions{Until: client.WaitUntil(*until), Any: *anyTask, Timeout: *timeout})
	if errors.Is(err, context.Canceled) {
		return ExitError{Code: 1, Message: "wait stopped"}
	}
	if err != nil {
		return err
	}
	for _, wait := range waits {
		if err := answer(ctx)(wait, nil); err != nil {
			return err
		}
	}
	if timedOut {
		return ExitError{Code: exitWaitTimeout, Message: "timed out after " + timeout.Round(time.Millisecond).String()}
	}
	return nil
}
