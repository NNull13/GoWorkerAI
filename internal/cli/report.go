package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// reportCommand runs goworker report.
func reportCommand(ctx context.Context, c *client.Client, args []string) error {
	return ReportCommand(ctx, c, args, os.Stdout)
}

// ReportCommand prints the audit report of a task and the tasks it launched.
func ReportCommand(ctx context.Context, c *client.Client, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print JSON response")
	// Accept the flag before or after the task ID.
	var id string
	for rest := args; ; {
		if err := flags.Parse(rest); err != nil {
			return usage(Usage("report"))
		}
		if flags.NArg() == 0 {
			break
		}
		if id != "" {
			return usage(Usage("report"))
		}
		id, rest = flags.Arg(0), flags.Args()[1:]
	}
	if id == "" {
		return usage(Usage("report"))
	}
	report, err := c.TaskReport(ctx, id)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	_, err = io.WriteString(out, FormatReport(report))
	return err
}

// FormatReport renders a task report and its children as human-readable tables.
func FormatReport(report client.TaskReport) string {
	var b strings.Builder
	writeReport(&b, report)
	b.WriteString("\nTOTALS\n")
	w := newTable(&b)
	writeTotalsHeader(w)
	writeTotalsRow(w, "TASK", report.Totals)
	if len(report.Children) > 0 || report.OmittedTasks > 0 {
		writeTotalsRow(w, "TREE", report.TreeTotals)
	}
	_ = w.Flush()
	return b.String()
}

func newTable(out io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
}

func writeReport(b *strings.Builder, r client.TaskReport) {
	t := r.Task
	fmt.Fprintf(b, "TASK %s\n", cell(t.ID))
	reason, more := t.Reason, ""
	if strings.Contains(strings.TrimRight(reason, "\n"), "\n") {
		reason, more, _ = strings.Cut(reason, "\n")
	}
	w := newTable(b)
	for _, row := range [][2]string{
		{"workflow", t.Workflow}, {"summary", t.Summary}, {"board", t.BoardID}, {"status", string(t.Status)},
		{"reason", reason}, {"parent", t.ParentID}, {"source", t.Source}, {"branch", t.Branch}, {"commit", t.Commit},
	} {
		_, _ = fmt.Fprintf(w, "  %s\t%s\n", row[0], dashEmpty(cell(row[1])))
	}
	if t.Handled {
		_, _ = fmt.Fprintf(w, "  handled\t%s\n", dashEmpty(cell(t.HandledNote)))
	}
	_ = w.Flush()
	if r.DetailOmitted {
		b.WriteString("  detail omitted: the report would exceed the size limit; totals still count this task\n")
	}
	if more != "" {
		b.WriteString("\nFAILURE\n")
		block(b, "  ", more)
	}
	if r.Brief != "" {
		b.WriteString("\nBRIEF\n")
		block(b, "  ", r.Brief)
	}
	if len(r.Choices) > 0 {
		b.WriteString("\nCHOICES\n")
		w := newTable(b)
		_, _ = fmt.Fprintln(w, "TASK\tWORKFLOW\tTOUCHES")
		for _, c := range r.Choices {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", cell(c.ID), dashEmpty(cell(c.Workflow)), dashEmpty(cell(touchList(c.Touches))))
		}
		_ = w.Flush()
		for _, c := range r.Choices {
			if c.Brief != "" {
				fmt.Fprintf(b, "  %s brief:\n", cell(c.ID))
				block(b, "    ", c.Brief)
			}
		}
	}
	if r.OmittedChoices > 0 {
		fmt.Fprintf(b, "  %d more choices are not listed\n", r.OmittedChoices)
	}
	if len(r.Steps) > 0 {
		b.WriteString("\nSTEPS\n")
		w := newTable(b)
		_, _ = fmt.Fprintln(w, "STEP\tMEMBER\tPROFILE\tPROVIDER\tMODEL\tWAITED\tDURATION\tIN\tCACHED\tOUT")
		for _, s := range r.Steps {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", cell(s.StepID), dashEmpty(cell(s.Member)), dashEmpty(cell(s.Profile)), dashEmpty(cell(s.Provider)), dashEmpty(cell(s.Model)),
				formatMS(s.WaitedMS), formatMS(s.DurationMS), formatCount(s.TokensIn), formatCount(s.TokensCached), formatCount(s.TokensOut))
		}
		_ = w.Flush()
	}
	if len(r.Decisions) > 0 {
		b.WriteString("\nDECISIONS\n")
		for _, d := range r.Decisions {
			writeDecision(b, d)
		}
	}
	if len(r.Checks) > 0 {
		b.WriteString("\nCHECKS\n")
		w := newTable(b)
		_, _ = fmt.Fprintln(w, "STEP\tRESULT\tEXIT\tSCOPE\tREPAIRED\tFAILED")
		for _, c := range r.Checks {
			var failed []string
			for _, f := range c.Failures {
				failed = append(failed, cell(f.Package))
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%t\t%s\n", cell(c.StepID), cell(c.Result), c.ExitCode, dashEmpty(cell(c.ScopeResult)), c.Repaired, joinOrDash(failed))
		}
		_ = w.Flush()
	}
	if len(r.Repairs) > 0 {
		b.WriteString("\nREPAIRS\n")
		w := newTable(b)
		_, _ = fmt.Fprintln(w, "STEP\tATTEMPT\tSTATE\tSCOPE\tKIND")
		for _, p := range r.Repairs {
			_, _ = fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", cell(p.StepID), p.Attempt, cell(p.State), dashEmpty(cell(p.ScopeResult)), dashEmpty(cell(p.Kind)))
		}
		_ = w.Flush()
		for _, p := range r.Repairs {
			if p.Excerpt != "" {
				fmt.Fprintf(b, "  %s repair %d%s:\n", cell(p.StepID), p.Attempt, truncatedMark(p.Truncated))
				block(b, "    ", p.Excerpt)
			}
		}
	}
	if len(r.Handoffs) > 0 {
		b.WriteString("\nHANDOFFS\n")
		for _, h := range r.Handoffs {
			fmt.Fprintf(b, "  %s %s%s:\n", cell(h.StepID), cell(h.Kind), truncatedMark(h.Truncated))
			block(b, "    ", h.Excerpt)
		}
	}
	if len(r.Approvals) > 0 {
		b.WriteString("\nAPPROVALS\n")
		w := newTable(b)
		_, _ = fmt.Fprintln(w, "APPROVAL\tSTEP\tSTATE\tBY\tREVISIONS")
		for _, a := range r.Approvals {
			by := "-"
			if a.DecidedBy != nil {
				by = cell(a.DecidedBy.String())
			}
			_, _ = fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%d/%d\n", cell(a.ID), a.Step, cell(string(a.State)), by, a.Revisions, a.MaxRevisions)
		}
		_ = w.Flush()
		for _, a := range r.Approvals {
			if a.Feedback != "" {
				fmt.Fprintf(b, "  %s feedback:\n", cell(a.ID))
				block(b, "    ", a.Feedback)
			}
			if a.Reason != "" {
				fmt.Fprintf(b, "  %s reason:\n", cell(a.ID))
				block(b, "    ", a.Reason)
			}
		}
	}
	if len(r.OutOfScope) > 0 {
		b.WriteString("\nOUT OF SCOPE\n")
		for _, n := range r.OutOfScope {
			fmt.Fprintf(b, "  step %d %s:\n", n.Step, cell(n.Source))
			block(b, "    ", n.Text)
		}
	}
	if r.OmittedTasks > 0 {
		fmt.Fprintf(b, "\n%d more tasks below this one are counted in the totals but not listed\n", r.OmittedTasks)
	}
	for _, child := range r.Children {
		b.WriteString("\n")
		writeReport(b, child)
	}
}

func truncatedMark(truncated bool) string {
	if truncated {
		return " [truncated]"
	}
	return ""
}

// touchList joins the one-path-per-line touches field into one cell.
func touchList(touches string) string {
	var paths []string
	for _, line := range strings.Split(touches, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, ", ")
}

// cell makes untrusted text safe for one table cell: it stays on one line and
// carries no terminal control sequence.
func cell(text string) string {
	var b strings.Builder
	writeSafe(&b, text, true)
	return b.String()
}

// lines returns text with everything escaped but its line breaks.
func lines(text string) string {
	var b strings.Builder
	block(&b, "", text)
	return strings.TrimSuffix(b.String(), "\n")
}

// block writes text indented, one escaped line per line of the text, so
// multi-line values stay visible and complete.
func block(b *strings.Builder, indent, text string) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		b.WriteString(indent)
		writeSafe(b, line, false)
		b.WriteString("\n")
	}
}

// writeSafe escapes control, formatting and invalid characters. With
// oneLine, line breaks and tabs are escaped too.
func writeSafe(b *strings.Builder, text string, oneLine bool) {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(b, "\\x%02x", text[i])
		case r == '\n' && oneLine:
			b.WriteString(`\n`)
		case r == '\t' && oneLine:
			b.WriteString(`\t`)
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(b, "\\x%02x", r)
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029':
			fmt.Fprintf(b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
}

func writeTotalsHeader(w io.Writer) {
	_, _ = fmt.Fprintln(w, "SCOPE\tTASKS\tSTEPS\tWAITED\tDURATION\tIN\tCACHED\tOUT\tFAILED-CHECKS\tREPAIRS\tREVISIONS")
}

func writeTotalsRow(w io.Writer, scope string, t client.ReportTotals) {
	_, _ = fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\n", scope, t.Tasks, t.Steps, formatMS(t.WaitedMS), formatMS(t.DurationMS),
		formatCount(t.TokensIn), formatCount(t.TokensCached), formatCount(t.TokensOut), t.FailedChecks, t.Repairs, t.Revisions)
}

func formatMS(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).String()
}

// formatCount shows an unknown token count as a dash, not as zero.
func formatCount(n *int64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatInt(*n, 10)
}
