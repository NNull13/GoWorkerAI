package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli/edit"
)

// TeamCommand runs goworker team.
func TeamCommand(ctx context.Context, c *client.Client, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("team", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print JSON response")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return usage(Usage("team"))
	}
	resp, err := c.Team(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(resp)
	}
	_, err = io.WriteString(out, FormatTeamTable(resp))
	return err
}

// teamCommand shows one member or what each one did, or changes the team.
func teamCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	switch {
	case args[0] == "show" && len(args) == 2:
		return showEntry(ctx, c, func(config edit.Document) (edit.Document, error) { return edit.Member(config, args[1]) })
	case args[0] == "work":
		flags := flag.NewFlagSet("team work", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		days := flags.Int("days", 0, "how many days back")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return usage(Usage("team"))
		}
		return answer(ctx)(c.TeamWork(ctx, *days))
	default:
		return editMember(ctx, deps, c, args[0], args[1:])
	}
}

// FormatTeamTable renders team members as a human-readable table.
func FormatTeamTable(resp client.TeamResponse) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tROLE\tPROVIDER\tMODEL\tACCESS\tTOOLS\tMCP\tSKILLS\tLOAD\tQUEUED\tTOKENS-7D")
	for _, m := range resp.Members {
		model := m.Model
		if len(m.Models) > 1 {
			model = strategyWords(m.Models, m.ModelStrategy)
		}
		provider := m.Adapter
		if len(m.Alternates) > 0 {
			names := []string{m.Adapter}
			for _, alternate := range m.Alternates {
				names = append(names, strings.TrimSuffix(alternate.Adapter+"/"+alternate.Model, "/"))
			}
			provider = strategyWords(names, m.AdapterStrategy)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			dashEmpty(m.Name),
			dashEmpty(m.Role),
			dashEmpty(provider),
			dashEmpty(model),
			dashEmpty(m.Access),
			joinOrDash(m.Tools),
			joinOrDash(m.MCP),
			joinOrDash(m.Skills),
			formatMemberLoad(m),
			len(m.Queued),
			formatTeamTokens(m.Usage7d),
		)
	}
	_ = w.Flush()
	return b.String()
}

// strategyWords lists what a member can use, with ">" when the order matters.
func strategyWords(names []string, strategy string) string {
	separator := " > "
	if strategy == "rotate" {
		separator = ", "
	}
	return strings.Join(names, separator) + " (" + strategy + ")"
}

// formatMemberLoad shows running role steps against the member's limit.
func formatMemberLoad(m client.TeamMember) string {
	if m.MaxParallel <= 0 {
		return "-"
	}
	return strconv.Itoa(len(m.Running)) + "/" + strconv.Itoa(m.MaxParallel)
}

func dashEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func joinOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ",")
}

func formatTeamTokens(u client.TeamUsage) string {
	if u.TokensIn == nil && u.TokensOut == nil {
		return "-"
	}
	in := "-"
	if u.TokensIn != nil {
		in = strconv.FormatInt(*u.TokensIn, 10)
	}
	out := "-"
	if u.TokensOut != nil {
		out = strconv.FormatInt(*u.TokensOut, 10)
	}
	return in + "/" + out
}

// workflowsCommand lists what the team can do, or shows one workflow with what
// it asks for and what it gives back.
func workflowsCommand(ctx context.Context, deps Deps, c *client.Client, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "templates":
		return listTemplates(ctx, deps)
	case len(args) == 2 && args[0] == "show":
		return showEntry(ctx, c, func(config edit.Document) (edit.Document, error) {
			return edit.Entry(config, "workflows", "workflow", args[1])
		})
	case len(args) > 1:
		return editWorkflow(ctx, deps, c, args[0], args[1:])
	}
	list, err := c.Workflows(ctx)
	if err != nil || len(args) == 0 {
		return answer(ctx)(list, err)
	}
	i := slices.IndexFunc(list.Workflows, func(w client.WorkflowInfo) bool { return w.Name == args[0] })
	if i < 0 {
		return &client.APIError{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: "workflow not found"}
	}
	return answer(ctx)(list.Workflows[i], nil)
}

// listTemplates lists the workflows that are ready to add.
func listTemplates(ctx context.Context, deps Deps) error {
	list, err := edit.Templates(deps.Templates)
	if err != nil {
		return err
	}
	var b strings.Builder
	w := newTable(&b)
	_, _ = fmt.Fprintln(w, "TEMPLATE\tFOR")
	for _, t := range list {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", t.Name, t.Description)
	}
	_ = w.Flush()
	outputOf(ctx).next(&b, "workflows add NAME --template TEMPLATE")
	return say(ctx, map[string]any{"templates": list}, b.String())
}

func (o output) viewWorkflows(b *strings.Builder, list []client.WorkflowInfo) {
	if len(list) == 0 {
		b.WriteString("No workflows are published.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "WORKFLOW\tASKS FOR\tPROJECTS\tFOR")
	for _, flow := range list {
		var needs []string
		for _, input := range flow.Inputs {
			if input.Required {
				needs = append(needs, cell(input.Name))
			}
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(flow.Name), joinOrDash(needs), cell(joinOrDash(flow.Projects)), dashEmpty(clip(flow.Description, maxCell)))
	}
	_ = w.Flush()
	o.next(b, "workflows "+list[0].Name)
}

func (o output) viewWorkflow(b *strings.Builder, flow client.WorkflowInfo) {
	fmt.Fprintf(b, "Workflow %s\n", cell(flow.Name))
	if flow.Description != "" {
		block(b, "  ", flow.Description)
	}
	fmt.Fprintf(b, "  projects: %s\n", cell(joinOrDash(flow.Projects)))
	writeFields(b, "asks for", flow.Inputs)
	writeFields(b, "gives back", flow.Returns)
	if flow.ChangesFiles {
		b.WriteString("  changes files of the project\n")
	}
	if len(flow.Actions) > 0 {
		fmt.Fprintf(b, "  acts outside: %s\n", cell(strings.Join(flow.Actions, ", ")))
	}
	if flow.NeedsPerson {
		b.WriteString("  waits for a person to approve\n")
	}
	if len(flow.Projects) > 0 {
		line := "submit " + flow.Name + " --project " + flow.Projects[0]
		if len(flow.Inputs) > 0 {
			line += " --input FILE"
		}
		o.next(b, line)
	}
}

func writeFields(b *strings.Builder, title string, fields []client.WorkflowField) {
	if len(fields) == 0 {
		return
	}
	b.WriteString("  " + title + ":\n")
	for _, field := range fields {
		line := "    " + cell(field.Name) + " (" + cell(field.Type)
		if !field.Required {
			line += ", optional"
		}
		if len(field.Enum) > 0 {
			line += ", one of " + cell(strings.Join(field.Enum, "|"))
		}
		line += ")"
		if field.Description != "" {
			line += ": " + cell(field.Description)
		}
		b.WriteString(line + "\n")
	}
}

// viewTeamWork lists what each member did in the tasks that ended.
func viewTeamWork(b *strings.Builder, work client.TeamWork) {
	if len(work.Work) == 0 {
		fmt.Fprintf(b, "No task ended in the last %d days.\n", work.Days)
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "MEMBER\tTASK\tWORKFLOW\tSTEP\tOUTCOME\tROUNDS\tSENT-BACK")
	for _, one := range work.Work {
		back := one.SentBack.Review + one.SentBack.Person + one.SentBack.Rules
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%d\n", dashEmpty(cell(one.Member)), cell(one.TaskID), cell(one.Workflow), cell(one.StepID), one.Outcome, one.Rounds, back)
	}
	_ = w.Flush()
}
