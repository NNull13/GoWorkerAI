package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// choosePath answers the decision that a paused task waits on.
func choosePath(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return usage(Usage("choose"))
	}
	task, err := c.GetTask(ctx, args[0])
	if err != nil {
		return err
	}
	if task.Question == nil {
		return fmt.Errorf("task %s is %s and does not wait for a path", task.ID, task.Status)
	}
	task, err = c.ChoosePath(ctx, task.ID, client.ChoosePathRequest{Decision: task.Question.Step, Path: args[1]})
	if err != nil {
		return err
	}
	return printJSON(task)
}

// printQuestion prints what is missing for a decision and the paths to choose
// from. The commands that choose one are the next actions of the item.
func printQuestion(w io.Writer, q client.TaskDecision) {
	missing := make([]string, len(q.Missing))
	for i, field := range q.Missing {
		missing[i] = cell(field)
	}
	_, _ = fmt.Fprintf(w, "  decision %s is open: %s has no value\n", cell(q.Step), strings.Join(missing, ", "))
	for _, path := range q.Paths {
		line := "  path " + cell(path.Name)
		if path.Label != "" {
			line += ": " + cell(path.Label)
		}
		if path.Finish {
			line += " (ends the task)"
		}
		_, _ = fmt.Fprintln(w, line)
	}
}

// writeDecision writes the path that a decision took and the rules that led to
// it.
func writeDecision(b *strings.Builder, d client.TaskDecision) {
	fmt.Fprintf(b, "  %s: %s, %s", cell(d.Step), cell(d.Path), decidedBy(d))
	if d.Now != "" {
		fmt.Fprintf(b, "; the rules would now give %s", cell(d.Now))
	}
	b.WriteString("\n")
	for _, r := range d.Readings {
		got := "no value"
		if r.Got != nil {
			got = fmt.Sprintf("%q", *r.Got)
		}
		fmt.Fprintf(b, "    %s: %s %s %q? %s (%s)\n", cell(r.Path), cell(r.Field), cell(r.Is), r.Value, cell(r.Met), got)
	}
}

func decidedBy(d client.TaskDecision) string {
	switch d.By {
	case client.DecidedByRules:
		return "by its rules"
	case client.DecidedByUnknown:
		return "because a value was missing"
	case client.DecidedByPerson:
		return "chosen by a person because a value was missing"
	case client.DecidedByRound:
		return "kept from an earlier round"
	}
	return cell(d.By)
}
