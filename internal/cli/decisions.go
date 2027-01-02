package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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
		return ExitError{Code: 4, Message: fmt.Sprintf("task %s is %s and does not wait for a path", task.ID, task.Status)}
	}
	task, err = c.ChoosePath(ctx, task.ID, client.ChoosePathRequest{Decision: task.Question.Step, Path: args[1]})
	if err != nil {
		return err
	}
	return answer(ctx)(task, nil)
}

// tryDecision prints the path that a decision of the catalog gives for some
// values, with the evaluator that tasks use.
func tryDecision(ctx context.Context, catalog workflows.Catalog, args []string) error {
	if len(args) < 2 {
		return usage(Usage("config"))
	}
	flags := flag.NewFlagSet("config try", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	given := flags.String("values", "{}", "the values of the fields that the rules read, as a JSON object")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 {
		return usage(Usage("config"))
	}
	flow, ok := catalog.Workflows[args[0]]
	if !ok {
		return fmt.Errorf("the configuration has no workflow %q", args[0])
	}
	step, _, ok := (workflows.Workflow{Steps: flow.AllSteps()}).Step(args[1])
	if !ok || step.Decision == nil {
		return fmt.Errorf("workflow %q has no decision %q", args[0], args[1])
	}
	data := []byte(*given)
	if *given == "-" {
		var err error
		if data, err = readInput("-"); err != nil {
			return err
		}
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return usage("--values must be a JSON object, such as {\"input.amount\": 1000.5}")
	}
	ruling, err := step.Decision.Try(values)
	if err != nil {
		return err
	}
	return answer(ctx)(ruling, nil)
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

// answerTask answers the question that an agent of a paused task asked.
func answerTask(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 {
		return usage(Usage("answer"))
	}
	text := args[1]
	if text == "-" {
		data, err := readInput("-")
		if err != nil {
			return usage(err.Error())
		}
		text = string(data)
	}
	task, err := c.GetTask(ctx, args[0])
	if err != nil {
		return err
	}
	if task.AnswerNeeded == nil {
		return ExitError{Code: 4, Message: fmt.Sprintf("task %s is %s and does not wait for an answer", task.ID, task.Status)}
	}
	return answer(ctx)(c.AnswerTask(ctx, task.ID, client.AnswerTaskRequest{Number: task.AnswerNeeded.Number, Answer: text}))
}

func writeAgentQuestion(b *strings.Builder, q client.AgentQuestion) {
	fmt.Fprintf(b, "  %s asks:\n", cell(q.Step))
	block(b, "    ", q.Text)
}

// recoverCommand shows or decides what happens to an interrupted task.
func recoverCommand(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 2 || args[1] == "" {
		return usage(Usage("recover"))
	}
	if args[0] == "show" {
		result, err := c.Recovery(ctx, args[1])
		if err != nil {
			return err
		}
		return answer(ctx)(result, nil)
	}
	switch args[0] {
	case "discard", "keep", "retry":
	default:
		return usage(Usage("recover"))
	}
	result, err := c.Recover(ctx, args[1], args[0])
	if err != nil {
		return err
	}
	return answer(ctx)(result, nil)
}
