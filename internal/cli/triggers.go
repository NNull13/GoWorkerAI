package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"slices"

	"github.com/NNull13/GoWorkerAI/client"
)

func triggersCommand(ctx context.Context, c *client.Client, args []string) error {
	const hint = "usage: goworker triggers list | log [ID] | pause ID | resume ID | run|fire ID --request-id ID [--input FILE|-]"
	switch {
	case len(args) == 1 && args[0] == "list":
		return printResult(c.ListTriggers(ctx))
	case len(args) <= 2 && len(args) > 0 && args[0] == "log":
		return triggerLog(ctx, c, args[1:])
	case len(args) == 2 && args[0] == "pause":
		return printResult(c.PauseTrigger(ctx, args[1]))
	case len(args) == 2 && args[0] == "resume":
		return printResult(c.ResumeTrigger(ctx, args[1]))
	case len(args) >= 2 && (args[0] == "run" || args[0] == "fire"):
		flags := flag.NewFlagSet("triggers "+args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		requestID := flags.String("request-id", "", "idempotency key for the event")
		input := flags.String("input", "", "JSON event data file or - for stdin")
		if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *requestID == "" {
			return usage(hint)
		}
		req := client.FireTriggerRequest{RequestID: *requestID}
		if *input != "" {
			raw, err := readInput(*input)
			if err != nil {
				return usage(err.Error())
			}
			req.Data = json.RawMessage(raw)
		}
		return printResult(c.FireTrigger(ctx, args[1], req))
	default:
		return usage(hint)
	}
}

func triggerLog(ctx context.Context, c *client.Client, args []string) error {
	items, err := c.ListTriggers(ctx)
	if err != nil {
		return err
	}
	events := make([]client.Event, 0)
	for _, item := range items {
		if len(args) == 0 || args[0] == item.ID {
			events = append(events, item.Events...)
		}
		if len(args) == 1 && args[0] == item.ID {
			return printJSON(events)
		}
	}
	if len(args) == 1 {
		return &client.APIError{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: "trigger not found"}
	}
	slices.SortFunc(events, func(a, b client.Event) int { return cmp.Compare(b.Seq, a.Seq) })
	return printJSON(events)
}

func printResult[T any](value T, err error) error {
	if err != nil {
		return err
	}
	return printJSON(value)
}
