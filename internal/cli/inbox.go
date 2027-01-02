package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// inboxCommand prints what needs the operator (inbox) or its first item
// (next), as text by default and as JSON with --json.
func inboxCommand(ctx context.Context, c *client.Client, args []string, globals string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print JSON")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage(Usage(args[0]))
	}
	inbox, err := c.Inbox(ctx)
	if err != nil {
		return err
	}
	if args[0] == "next" {
		inbox = firstMatter(inbox)
		if *asJSON {
			if items := slices.Concat(inbox.Items, inbox.Ready); len(items) > 0 {
				return printJSON(items[0])
			}
			return printJSON(nil)
		}
	} else if *asJSON {
		return printJSON(inbox)
	}
	if len(inbox.Items) == 0 {
		fmt.Println("Nothing needs you.")
	}
	for _, item := range inbox.Items {
		printInboxItem(os.Stdout, item, globals)
	}
	if len(inbox.Ready) > 0 {
		fmt.Println("Finished work, ready to deliver:")
	}
	for _, item := range inbox.Ready {
		printInboxItem(os.Stdout, item, globals)
	}
	return nil
}

// firstMatter keeps only the first thing to do. Finished work stops nothing, so
// it comes after everything that does.
func firstMatter(inbox client.Inbox) client.Inbox {
	if len(inbox.Items) > 0 {
		return client.Inbox{Items: inbox.Items[:1]}
	}
	return client.Inbox{Ready: inbox.Ready[:min(len(inbox.Ready), 1)]}
}

func printInboxItem(w io.Writer, item client.InboxItem, globals string) {
	line := fmt.Sprintf("%s  %s  %s", item.Kind, item.TaskID, item.Workflow)
	switch item.Kind {
	case client.InboxDisk:
		// The daemon wrote the whole reason, which says what to do: none is cut.
		line, item.Reason = item.Kind+"  "+item.Reason, ""
	case client.InboxAutonomyPaused:
		line = item.Kind
	case client.InboxTrigger:
		line = fmt.Sprintf("%s  %s  %s", item.Kind, item.TriggerID, item.Workflow)
	case client.InboxReady:
		if item.Into != "" {
			line += "  into " + cell(item.Into)
		}
	case client.InboxBudget:
		if item.ResumeAt != nil {
			line += "  resumes " + item.ResumeAt.Local().Format("2006-01-02 15:04")
		}
	case client.InboxApproval:
		line += fmt.Sprintf("  after step %d", item.Step)
		if item.Member != "" {
			line += " by " + item.Member
		}
		if item.Action != nil {
			line += "  to " + cell(item.Action.Name)
		}
	case client.InboxPaused:
		switch {
		case item.Reason == client.PauseConfigChanged:
			line += "  a step's permissions changed; repin to continue with the current configuration"
		case item.Reason == client.PauseDecisionNeeded:
			line += "  a value is missing; choose a path"
		case item.Reason == client.PauseAnswerNeeded:
			line += "  an agent asks for a value"
		case item.Reason == client.PauseStartApproval:
			line += "  approve it so that it starts"
		case item.Reason == client.PauseLoginRequired:
			line += "  log in to the provider, then resume"
		case item.ResumeAt != nil:
			line += "  resumes " + item.ResumeAt.Local().Format("2006-01-02 15:04")
		}
	}
	if item.Summary != "" {
		line += "  " + cell(item.Summary)
	}
	if item.Reason != "" {
		// goworker report prints the rest of a long failure.
		reason, _, _ := strings.Cut(item.Reason, "\n")
		line += "  (" + cell(reason) + ")"
	}
	_, _ = fmt.Fprintln(w, line)
	if item.Holds != "" {
		_, _ = fmt.Fprintf(w, "  project %s is held: its queued tasks wait until this task is recovered\n", item.Holds)
	}
	if item.Question != nil {
		printQuestion(w, *item.Question)
	}
	if item.AnswerNeeded != nil {
		var question strings.Builder
		writeAgentQuestion(&question, *item.AnswerNeeded)
		_, _ = io.WriteString(w, question.String())
	}
	if item.Verdict != "" {
		var review strings.Builder
		review.WriteString("  reviewer verdict: ")
		writeSafe(&review, item.Verdict, true)
		review.WriteString("\n")
		if strings.TrimSpace(item.Findings) != "" {
			review.WriteString("  findings:\n")
			block(&review, "    ", item.Findings)
		}
		_, _ = io.WriteString(w, review.String())
	}
	if item.Risk != nil && len(item.Risk.Reasons) > 0 {
		var why strings.Builder
		why.WriteString("  why a person decides:\n")
		for _, reason := range item.Risk.Reasons {
			block(&why, "    ", reason)
		}
		if item.Risk.Blocked {
			why.WriteString("  the rails block this change: approving it needs --reason\n")
		}
		_, _ = io.WriteString(w, why.String())
	}
	if len(item.Conflicts) > 0 {
		var files strings.Builder
		files.WriteString("  conflicts:\n")
		for _, file := range item.Conflicts {
			block(&files, "    ", file)
		}
		files.WriteString("  to resolve them, merge the branch of the task into the target in your checkout with git\n")
		_, _ = io.WriteString(w, files.String())
	}
	for _, action := range item.NextActions {
		_, _ = fmt.Fprintln(w, "  "+strings.Replace(action, "goworker ", "goworker "+globals, 1))
	}
}
