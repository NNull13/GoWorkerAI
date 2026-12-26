package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func submit(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 {
		return usage(Usage("submit"))
	}
	flags := flag.NewFlagSet("submit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	project := flags.String("project", "", "project ID")
	input := flags.String("input", "", "JSON input file or - for stdin")
	key := flags.String("key", "", "idempotency key")
	base := flags.String("base", "", "task whose work the new one starts from")
	acceptance := flags.String("acceptance", "", "what must be true for the work to be accepted, one criterion per line")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *project == "" {
		return usage(Usage("submit"))
	}
	data := []byte("{}")
	if *input != "" {
		var err error
		data, err = readInput(*input)
		if err != nil {
			return usage(err.Error())
		}
	}
	task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{
		Workflow: args[0], Project: *project, Inputs: data, Key: *key, BaseTask: *base, Acceptance: *acceptance,
	})
	if err != nil {
		return err
	}
	return answer(ctx)(task, nil)
}

func resubmit(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("resubmit"))
	}
	flags := flag.NewFlagSet("resubmit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cancel := flags.Bool("cancel", false, "cancel a paused task first")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage(Usage("resubmit"))
	}
	source, err := c.GetTask(ctx, args[0])
	if err != nil {
		return err
	}
	// Refused before --cancel stops it.
	if source.Resolves != "" {
		return fmt.Errorf("task %s resolves a conflict and cannot be submitted again; run goworker resolve %s", source.ID, source.Resolves)
	}
	switch source.Status {
	case client.TaskPaused:
		if !*cancel {
			return fmt.Errorf("task %s is paused; use --cancel to cancel it before resubmitting", source.ID)
		}
		accepted, err := c.CancelTask(ctx, source.ID)
		if err != nil {
			return fmt.Errorf("cancel source task: %w", err)
		}
		if !accepted.Accepted {
			return errors.New("cancel source task: cancellation was not accepted")
		}
		current, err := c.GetTask(ctx, source.ID)
		if err != nil {
			return err
		}
		if current.Status != client.TaskCancelled {
			return fmt.Errorf("source task is %s after cancellation; retry once it is terminal", current.Status)
		}
	case client.TaskFailed, client.TaskRejected, client.TaskCancelled, client.TaskInterrupted, client.TaskSucceeded:
	default:
		return fmt.Errorf("task %s is %s; resubmit requires a terminal or paused task", source.ID, source.Status)
	}
	task, err := c.SubmitTask(ctx, client.SubmitTaskRequest{
		Workflow: source.Workflow, Project: source.Project, Inputs: source.Inputs, BaseTask: source.BaseTask, Acceptance: source.Acceptance,
	})
	if err != nil {
		return err
	}
	return answer(ctx)(task, nil)
}

func readInput(path string) ([]byte, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		input = f
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(input, int64(limit+1+len(utf8BOM))))
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, utf8BOM)
	if len(data) > limit || !json.Valid(data) {
		return nil, fmt.Errorf("input must be valid JSON of at most %d bytes", limit)
	}
	return data, nil
}

// utf8BOM starts a file that some Windows editors save; it is not content.
var utf8BOM = []byte("\xef\xbb\xbf")

// listTasks lists every unfinished task and the newest finished ones. When
// older finished tasks remain, it says on stderr how to read them.
func listTasks(ctx context.Context, c *client.Client, args []string) (client.TaskPage, error) {
	flags := flag.NewFlagSet("list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	all := flags.Bool("all", false, "include handled tasks")
	before := flags.String("before", "", "list finished tasks older than TASK")
	commit := flags.String("commit", "", "find the task whose work a commit brought")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *commit != "" && (*all || *before != "") {
		return client.TaskPage{}, usage(Usage("list"))
	}
	if *commit != "" {
		return tasksOfCommit(ctx, c, *commit)
	}
	page, err := c.ListTasks(ctx, client.ListTasksOptions{Before: *before})
	if err != nil {
		return client.TaskPage{}, err
	}
	if page.Next != "" {
		fmt.Fprintf(os.Stderr, "older finished tasks: goworker list --before %s\n", page.Next)
	}
	page.Tasks = visibleTasks(page.Tasks, *all)
	return page, nil
}

// visibleTasks hides handled tasks unless all is set. It keeps an empty list
// a JSON array.
func visibleTasks(list []client.Task, all bool) []client.Task {
	if all {
		return list
	}
	open := make([]client.Task, 0, len(list))
	for _, task := range list {
		if !task.Handled {
			open = append(open, task)
		}
	}
	return open
}

// minCommitPrefix is the shortest commit ID that tasksOfCommit looks for, as
// long as the ones git abbreviates.
const minCommitPrefix = 7

// tasksOfCommit finds, in the whole history, the task that commit belongs to:
// it is the commit of the task's branch or the one that brought the work into
// another branch. commit may be a prefix of the ID.
func tasksOfCommit(ctx context.Context, c *client.Client, commit string) (client.TaskPage, error) {
	if len(commit) < minCommitPrefix {
		return client.TaskPage{}, usage(fmt.Sprintf("--commit needs at least %d characters", minCommitPrefix))
	}
	var found []client.Task
	opts := client.ListTasksOptions{Limit: 1000}
	for {
		page, err := c.ListTasks(ctx, opts)
		if err != nil {
			return client.TaskPage{}, err
		}
		for _, task := range page.Tasks {
			if task.Delivery != nil && strings.HasPrefix(task.Delivery.Commit, commit) ||
				task.Integration != nil && strings.HasPrefix(task.Integration.Commit, commit) {
				found = append(found, task)
			}
		}
		if page.Next == "" {
			break
		}
		opts.Before = page.Next
	}
	if len(found) == 0 {
		return client.TaskPage{}, ExitError{Code: 3, Message: "no task has commit " + commit}
	}
	return client.TaskPage{Tasks: found}, nil
}

func handleTask(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return usage(Usage("handle"))
	}
	flags := flag.NewFlagSet("handle", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	note := flags.String("note", "", "why the task needs no further action")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || strings.TrimSpace(*note) == "" {
		return usage(Usage("handle"))
	}
	// The daemon checks the submitted length before it trims; do the same.
	if len(*note) > client.MaxHandledNoteBytes {
		return usage(fmt.Sprintf("note is longer than %d bytes", client.MaxHandledNoteBytes))
	}
	trimmed := strings.TrimSpace(*note)
	response, err := c.HandleTask(ctx, args[0], trimmed)
	if err != nil {
		return err
	}
	return answer(ctx)(response, nil)
}
