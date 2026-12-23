package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// logsCommand runs goworker logs.
func logsCommand(ctx context.Context, c *client.Client, args []string) error {
	info, err := os.Stdout.Stat()
	return runLogs(ctx, c, args, os.Stdout, os.Stderr, err == nil && info.Mode()&os.ModeCharDevice != 0)
}

// runLogs lists the logs of a task, as a table when terminal is true and as
// JSON otherwise, or prints the end of one log. A note on stderr says when the
// log was cut.
func runLogs(ctx context.Context, c *client.Client, args []string, out, notes io.Writer, terminal bool) error {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	step := flags.String("step", "", "step ID")
	round := flags.Int("round", 0, "round of the step")
	repair := flags.Int("repair", -1, "repair attempt")
	tail := flags.Int("tail", 0, "bytes from the end")
	// Accept the flags before or after the task ID.
	var id string
	for rest := args; ; {
		if err := flags.Parse(rest); err != nil {
			return usage(Usage("logs"))
		}
		if flags.NArg() == 0 {
			break
		}
		if id != "" {
			return usage(Usage("logs"))
		}
		id, rest = flags.Arg(0), flags.Args()[1:]
	}
	if id == "" || *round < 0 || *tail < 0 || *repair < -1 || (*step == "" && (*round != 0 || *repair != -1 || *tail != 0)) {
		return usage(Usage("logs"))
	}
	if *step == "" {
		list, err := c.TaskLogs(ctx, id)
		if err != nil {
			return err
		}
		if !terminal {
			return json.NewEncoder(out).Encode(list)
		}
		return writeLogTable(out, list.Logs)
	}
	opts := client.TaskLogOptions{Step: *step, Round: *round, Tail: *tail}
	if *repair >= 0 {
		opts.Repair = repair
	}
	log, err := c.TaskLog(ctx, id, opts)
	if err != nil {
		return err
	}
	if _, err = io.WriteString(out, log.Text); err != nil {
		return err
	}
	if log.Truncated {
		_, err = fmt.Fprintf(notes, "log cut: showing the last %d bytes of %d\n", len(log.Text), log.Size)
	}
	return err
}

func writeLogTable(out io.Writer, logs []client.TaskLog) error {
	if len(logs) == 0 {
		_, err := fmt.Fprintln(out, "No logs.")
		return err
	}
	w := newTable(out)
	fmt.Fprintln(w, "STEP\tROUND\tREPAIR\tKIND\tSIZE\tTIME")
	for _, l := range logs {
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%d\t%s\n", cell(l.Step), l.Round, l.Repair, cell(l.Kind), l.Size, l.Time.Local().Format(time.DateTime))
	}
	return w.Flush()
}
