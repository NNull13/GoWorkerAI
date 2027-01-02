package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// output says how a command answers: with text for the person at a terminal, or
// with JSON for a program. The zero value answers with JSON.
type output struct {
	text bool
	// globals holds the global flags for the commands that the text names.
	globals string
}

type outputKey struct{}

// withOutput picks the output of a command and returns its arguments without
// the --json that asks for JSON on a terminal.
func withOutput(ctx context.Context, args []string, globals string) (context.Context, []string) {
	out := output{text: stdoutIsTerminal(), globals: globals}
	if last := len(args) - 1; last > 0 && args[last] == "--json" && !readsJSONFlag(args) {
		out.text, args = false, args[:last]
	}
	return context.WithValue(ctx, outputKey{}, out), args
}

// readsJSONFlag reports whether the command reads --json itself, or has no JSON
// to give.
func readsJSONFlag(args []string) bool {
	switch args[0] {
	case "team":
		return len(args) == 2
	case "inbox", "next", "limits", "models", "report", "init", "diff", "logs", "version":
		return true
	case "config":
		return len(args) > 1 && args[1] == "validate"
	case "token":
		return len(args) > 1 && args[1] == "create"
	}
	return false
}

func outputOf(ctx context.Context) output {
	out, _ := ctx.Value(outputKey{}).(output)
	return out
}

// answer returns the function that prints what the daemon said, or gives its
// error back.
func answer(ctx context.Context) func(value any, err error) error {
	return func(value any, err error) error {
		if err != nil {
			return err
		}
		out := outputOf(ctx)
		if !out.text {
			return printJSON(value)
		}
		return printText(out.view(value))
	}
}

// say prints text for a person, and value as JSON for a program.
func say(ctx context.Context, value any, text string) error {
	if !outputOf(ctx).text {
		return printJSON(value)
	}
	return printText(text)
}

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }

func printText(text string) error {
	_, err := io.WriteString(os.Stdout, text)
	return err
}

// next writes the lines that name the commands to run next.
func (o output) next(b *strings.Builder, commands ...string) {
	for _, command := range commands {
		b.WriteString("  goworker " + o.globals + command + "\n")
	}
}

// view is value as text. A value without a view of its own is shown as indented
// JSON.
func (o output) view(value any) string {
	var b strings.Builder
	switch v := value.(type) {
	case client.HubStatus:
		o.viewHub(&b, v)
	case client.Task:
		o.viewQueued(&b, v)
	case taskStatus:
		o.viewTask(&b, v)
	case client.WorkflowList:
		o.viewWorkflows(&b, v.Workflows)
	case client.WorkflowInfo:
		o.viewWorkflow(&b, v)
	case client.TaskResult:
		o.viewResult(&b, v)
	case client.TaskPage:
		viewTasks(&b, v.Tasks)
	case client.TaskWait:
		o.viewWait(&b, v)
	case client.Acceptance:
		viewAcceptance(&b, v)
	case client.PauseResult:
		b.WriteString("New work is paused. Running tasks finish.\n")
		o.next(&b, "resume")
	case client.ResumeResult:
		o.viewResumed(&b, v)
	case client.AutonomyResult:
		o.viewAutonomy(&b, v)
	case client.ApprovalList:
		o.viewApprovals(&b, v.Approvals)
	case client.Approval:
		viewApproval(&b, v)
	case client.Integration:
		viewIntegration(&b, v)
	case client.UsageReport:
		viewUsage(&b, v)
	case client.TeamWork:
		viewTeamWork(&b, v)
	case client.StorageStats:
		viewStorage(&b, v)
	case client.PruneResult:
		viewPruned(&b, v)
	case client.TriggerList:
		viewTriggers(&b, v.Triggers)
	case client.TriggerTrial:
		viewTrial(&b, v.Items)
	case client.EventList:
		viewEvents(&b, v.Events)
	case client.TokenList:
		viewTokens(&b, v.Tokens)
	case client.Identity:
		viewIdentity(&b, v)
	case client.Recovery:
		viewRecovery(&b, v)
	case client.RecoveryResult:
		o.viewRecovered(&b, v)
	default:
		indented := json.NewEncoder(&b)
		indented.SetIndent("", "  ")
		_ = indented.Encode(v)
	}
	return b.String()
}
