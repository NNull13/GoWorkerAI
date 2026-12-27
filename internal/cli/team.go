package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/NNull13/GoWorkerAI/v2/client"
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
