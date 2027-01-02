package cli

import (
	"cmp"
	"context"
	"flag"
	"io"
	"net/http"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli/edit"
)

// triggersCommand runs goworker triggers.
func triggersCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	switch {
	case len(args) == 2 && args[0] == "show":
		return showEntry(ctx, c, func(config edit.Document) (edit.Document, error) {
			return edit.Entry(config, "triggers", "trigger", args[1])
		})
	case len(args) > 1 && slices.Contains(editVerbs, args[0]):
		return editTrigger(ctx, deps, c, args[0], args[1:])
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.ListTriggers(ctx))
	case len(args) <= 2 && len(args) > 0 && args[0] == "log":
		return triggerLog(ctx, c, args[1:])
	case len(args) == 2 && args[0] == "try":
		return answer(ctx)(c.TryTrigger(ctx, client.TryTriggerRequest{ID: args[1]}))
	case len(args) == 1 && args[0] == "webhooks":
		return answer(ctx)(c.Webhooks(ctx))
	case len(args) == 2 && args[0] == "key":
		return answer(ctx)(c.CreateWebhookKey(ctx, args[1]))
	case (len(args) == 2 || len(args) == 3) && args[0] == "start":
		var req client.StartTriggerRequest
		if len(args) == 3 {
			req.Item = args[2]
		}
		return answer(ctx)(c.StartTrigger(ctx, args[1], req))
	case len(args) == 2 && args[0] == "pause":
		return answer(ctx)(c.PauseTrigger(ctx, args[1]))
	case len(args) == 2 && args[0] == "resume":
		return answer(ctx)(c.ResumeTrigger(ctx, args[1]))
	case len(args) == 2 && args[0] == "password":
		password, err := readPassword("Password of the mailbox")
		if err != nil {
			return usage(err.Error())
		}
		return answer(ctx)(c.SetTriggerPassword(ctx, args[1], password))
	case len(args) >= 2 && (args[0] == "run" || args[0] == "fire"):
		flags := flag.NewFlagSet("triggers "+args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		requestID := flags.String("request-id", "", "idempotency key for the event")
		input := flags.String("input", "", "JSON event data file or - for stdin")
		if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *requestID == "" {
			return usage(Usage("triggers"))
		}
		req := client.FireTriggerRequest{RequestID: *requestID}
		if *input != "" {
			raw, err := readInput(*input)
			if err != nil {
				return usage(err.Error())
			}
			req.Data = raw
		}
		return answer(ctx)(c.FireTrigger(ctx, args[1], req))
	default:
		return usage(Usage("triggers"))
	}
}

// triggerLog prints the history of one trigger, or of all of them, newest first.
func triggerLog(ctx context.Context, c *client.Client, args []string) error {
	list, err := c.ListTriggers(ctx)
	if err != nil {
		return err
	}
	triggers := list.Triggers
	if len(args) == 1 {
		triggers = slices.DeleteFunc(triggers, func(t client.Trigger) bool { return t.ID != args[0] })
		if len(triggers) == 0 {
			return &client.APIError{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: "trigger not found"}
		}
	}
	events := make([]client.Event, 0)
	for _, t := range triggers {
		events = append(events, t.Events...)
	}
	slices.SortFunc(events, func(a, b client.Event) int { return cmp.Compare(b.Seq, a.Seq) })
	return answer(ctx)(client.EventList{Events: events}, nil)
}
