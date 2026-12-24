package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func triggersCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return printResult(c.ListTriggers(ctx))
	case len(args) <= 2 && len(args) > 0 && args[0] == "log":
		return triggerLog(ctx, c, args[1:])
	case len(args) == 2 && args[0] == "try":
		return printResult(c.TryTrigger(ctx, client.TryTriggerRequest{ID: args[1]}))
	case len(args) == 1 && args[0] == "webhooks":
		return printResult(c.Webhooks(ctx))
	case len(args) == 2 && args[0] == "key":
		return printResult(c.CreateWebhookKey(ctx, args[1]))
	case (len(args) == 2 || len(args) == 3) && args[0] == "start":
		var req client.StartTriggerRequest
		if len(args) == 3 {
			req.Item = args[2]
		}
		return printResult(c.StartTrigger(ctx, args[1], req))
	case len(args) == 2 && args[0] == "pause":
		return printResult(c.PauseTrigger(ctx, args[1]))
	case len(args) == 2 && args[0] == "resume":
		return printResult(c.ResumeTrigger(ctx, args[1]))
	case len(args) == 2 && args[0] == "password":
		password, err := readPassword()
		if err != nil {
			return usage(err.Error())
		}
		return printResult(c.SetTriggerPassword(ctx, args[1], password))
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
		return printResult(c.FireTrigger(ctx, args[1], req))
	default:
		return usage(Usage("triggers"))
	}
}

// readPassword reads one line of stdin. On a terminal it asks for it and hides
// what the person types.
func readPassword() (string, error) {
	if promptIsTTY() {
		fmt.Fprint(promptOut, "Password of the mailbox: ")
		if err := terminalEcho("-echo"); err != nil {
			return "", fmt.Errorf("hide the password: %w", err)
		}
		defer func() {
			_ = terminalEcho("echo")
			fmt.Fprintln(promptOut)
		}()
	}
	line, err := bufio.NewReader(io.LimitReader(promptIn, 1<<10)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if line = strings.TrimSpace(line); line == "" {
		return "", errors.New("write the password on stdin")
	}
	return line, nil
}

func terminalEcho(mode string) error {
	cmd := exec.Command("stty", mode)
	cmd.Stdin = os.Stdin
	return cmd.Run()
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
	return printJSON(client.EventList{Events: events})
}

func printResult[T any](value T, err error) error {
	if err != nil {
		return err
	}
	return printJSON(value)
}
