package eval

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// reportCommand renders results files as one Markdown report.
func reportCommand(args []string, out io.Writer) error {
	flags := newFlags()
	target := flags.String("out", "", "report file")
	var files []string
	// Accept the flag before or after the files.
	for rest := args; ; {
		if flags.Parse(rest) != nil {
			return usage(Usage)
		}
		if flags.NArg() == 0 {
			break
		}
		files, rest = append(files, flags.Arg(0)), flags.Args()[1:]
	}
	if len(files) == 0 {
		return usage("eval report requires a results file")
	}
	reportDir := filepath.Dir(files[0])
	if *target != "" {
		reportDir = filepath.Dir(*target)
	}
	var results []Result
	cut := 0
	for _, file := range files {
		read, cutHere, err := readResultsFile(file)
		if err != nil {
			return err
		}
		for i := range read {
			if read[i].TaskReport == "" {
				continue
			}
			// A link in the report starts at the report's own directory.
			if read[i].TaskReport, err = relative(reportDir, filepath.Join(filepath.Dir(file), filepath.FromSlash(read[i].TaskReport))); err != nil {
				return err
			}
		}
		results = append(results, read...)
		cut += cutHere
	}
	if len(results) == 0 {
		return errors.New("the results files hold no runs")
	}
	text := markdown(results, cut)
	if *target == "" {
		_, err := io.WriteString(out, text)
		return err
	}
	if err := os.WriteFile(*target, []byte(text), 0o644); err != nil { //nolint:gosec // a report is meant to be shared
		return err
	}
	fmt.Fprintf(out, "%s written to %s\n", plural(len(results), "run"), *target)
	return nil
}

func readResultsFile(file string) (results []Result, cut int, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if results, cut, err = readResults(f); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", file, err)
	}
	return results, cut, nil
}

func relative(dir, file string) (string, error) {
	from, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	to, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(from, to)
	return filepath.ToSlash(rel), err
}

// totals sums a group of runs.
type totals struct {
	runs                 int
	outcomes             map[Outcome]int
	hidden, hiddenPassed int // runs with hidden tests
	interventions        int
	rounds, repairs      int
	wallMS               int64
	walls                []int64
	// A sum is nil when a run did not report the count.
	tokensIn, tokensCached, tokensOut, cost *int64
}

func totalsOf(runs []Result) totals {
	t := totals{
		runs: len(runs), outcomes: make(map[Outcome]int),
		tokensIn:     sumOf(runs, func(r Result) *int64 { return r.TokensIn }),
		tokensCached: sumOf(runs, func(r Result) *int64 { return r.TokensCached }),
		tokensOut:    sumOf(runs, func(r Result) *int64 { return r.TokensOut }),
		cost:         sumOf(runs, func(r Result) *int64 { return r.CostMicroUSD }),
	}
	for _, r := range runs {
		t.outcomes[r.Outcome]++
		if r.Hidden != nil {
			t.hidden++
			if r.Hidden.Pass {
				t.hiddenPassed++
			}
		}
		t.interventions += r.Interventions
		t.rounds += r.Rounds
		t.repairs += r.FixAttempts
		t.wallMS += r.WallMS
		t.walls = append(t.walls, r.WallMS)
	}
	return t
}

func (t totals) medianMS() int64 {
	if len(t.walls) == 0 {
		return 0
	}
	walls := slices.Sorted(slices.Values(t.walls))
	middle := len(walls) / 2
	if len(walls)%2 == 0 {
		return (walls[middle-1] + walls[middle]) / 2
	}
	return walls[middle]
}

// newTokens are the input tokens that no cache served.
func newTokens(in, cached *int64) *int64 {
	if in == nil || cached == nil {
		return nil
	}
	return new(*in - *cached)
}

// group is the runs that share a key, in the order they first appear.
type group struct {
	name string
	runs []Result
}

func groupBy(runs []Result, key func(Result) string) []group {
	var groups []group
	index := make(map[string]int)
	for _, r := range runs {
		name := key(r)
		i, ok := index[name]
		if !ok {
			i = len(groups)
			index[name] = i
			groups = append(groups, group{name: name})
		}
		groups[i].runs = append(groups[i].runs, r)
	}
	return groups
}

func label(r Result) string { return r.Label }

// markdown renders runs as a report. It depends only on them, so rendering the
// same results again gives the same text.
// markdown writes the report. cut is how many results were lost because their
// line in a results file stops short.
func markdown(runs []Result, cut int) string {
	var b strings.Builder
	setups := groupBy(runs, label)
	writeIntro(&b, runs)
	writeSummary(&b, setups)
	writeCases(&b, runs, setups)
	writeFailures(&b, runs)
	writeRuns(&b, runs)
	writeLimits(&b, runs, setups)
	if cut > 0 {
		fmt.Fprintf(&b, "- %s left out: the evaluation was cut while it wrote the result.\n", plural(cut, "more run"))
	}
	return b.String()
}

func writeIntro(b *strings.Builder, runs []Result) {
	first, last := runs[0].StartedAt, runs[0].StartedAt
	for _, r := range runs {
		if r.StartedAt.Before(first) {
			first = r.StartedAt
		}
		if r.StartedAt.After(last) {
			last = r.StartedAt
		}
	}
	correct := totalsOf(runs).outcomes[OutcomeCorrect]
	fmt.Fprintf(b, "# Evaluation report\n\n%d of %d runs did what their case expects.\n\n", correct, len(runs))
	if simulated(runs) {
		b.WriteString("> Some runs used the simulated agent, which edits no files. They exercise the evaluation, not the quality of the work.\n\n")
	}
	days := first.UTC().Format(time.DateOnly)
	if end := last.UTC().Format(time.DateOnly); end != days {
		days += " to " + end
	}
	fmt.Fprintf(b, "- Date: %s\n", days)
	writeList(b, "GoWorkerAI", runs, func(r Result) []string { return []string{buildText(r.Build)} })
	writeList(b, "Machine", runs, func(r Result) []string { return []string{r.Machine.String()} })
	writeList(b, "Models", runs, func(r Result) []string {
		names := make([]string, len(r.Models))
		for i, m := range r.Models {
			names[i] = m.String()
		}
		return names
	})
	b.WriteString("\n")
}

// writeList writes the distinct values of the runs as one line.
func writeList(b *strings.Builder, name string, runs []Result, values func(Result) []string) {
	var seen []string
	for _, r := range runs {
		for _, v := range values(r) {
			if !slices.Contains(seen, v) {
				seen = append(seen, v)
			}
		}
	}
	slices.Sort(seen)
	fmt.Fprintf(b, "- %s: %s\n", name, orDash(inline(strings.Join(seen, "; "))))
}

func buildText(b BuildInfo) string {
	commit := cmp.Or(b.Commit, "unknown commit")
	if b.Modified {
		commit += " with uncommitted changes"
	}
	if b.Version != "" {
		commit = b.Version + ", " + commit
	}
	return commit + ", " + b.Go
}

func simulated(runs []Result) bool {
	return slices.ContainsFunc(runs, func(r Result) bool {
		return slices.ContainsFunc(r.Models, func(m ModelUsed) bool { return m.Provider == agents.Fake })
	})
}

func writeSummary(b *strings.Builder, setups []group) {
	b.WriteString("## Summary\n\n")
	row(b, "Setup", "Runs", "Correct", "Failed in sight", "Failed silently", "Unfinished", "Hidden tests passed", "Asked a person", "Review rounds", "Repairs")
	rule(b, 10)
	for _, s := range setups {
		t := totalsOf(s.runs)
		row(b, s.name, strconv.Itoa(t.runs), share(t.outcomes[OutcomeCorrect], t.runs), strconv.Itoa(t.outcomes[OutcomeFailed]),
			strconv.Itoa(t.outcomes[OutcomeSilent]), strconv.Itoa(t.outcomes[OutcomeUnfinished]), share(t.hiddenPassed, t.hidden),
			strconv.Itoa(t.interventions), strconv.Itoa(t.rounds), strconv.Itoa(t.repairs))
	}
	b.WriteString("\n")
	row(b, "Setup", "Median time", "Total time", "New input tokens", "Cached input tokens", "Output tokens", "Cost (USD)", "Cost per correct run (USD)")
	rule(b, 8)
	for _, s := range setups {
		t := totalsOf(s.runs)
		perCorrect := "-"
		if correct := int64(t.outcomes[OutcomeCorrect]); correct > 0 && t.cost != nil {
			perCorrect = costText(new(*t.cost / correct))
		}
		row(b, s.name, timeText(t.medianMS()), timeText(t.wallMS), countText(newTokens(t.tokensIn, t.tokensCached)),
			countText(t.tokensCached), countText(t.tokensOut), costText(t.cost), perCorrect)
	}
	b.WriteString("\nA run fails in sight when the task failed or asked a person before the work was accepted. It fails silently when the task succeeded, asked nobody and was wrong. `?` is a count that a provider did not report.\n\n")
}

func share(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d (%d%%)", n, of, n*100/of)
}

func writeCases(b *strings.Builder, runs []Result, setups []group) {
	b.WriteString("## Correct runs by case\n\n")
	header := []string{"Case", "Expects"}
	for _, s := range setups {
		header = append(header, s.name)
	}
	row(b, header...)
	rule(b, len(header))
	for _, c := range groupBy(runs, func(r Result) string { return r.Case }) {
		cells := []string{c.name, c.runs[0].Expect}
		for _, s := range setups {
			mine := slices.DeleteFunc(slices.Clone(c.runs), func(r Result) bool { return r.Label != s.name })
			if len(mine) == 0 {
				cells = append(cells, "not run")
				continue
			}
			cells = append(cells, fmt.Sprintf("%d/%d", totalsOf(mine).outcomes[OutcomeCorrect], len(mine)))
		}
		row(b, cells...)
	}
	b.WriteString("\n")
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// sentence gives text a capital letter and a full stop.
func sentence(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + strings.TrimSuffix(text[size:], ".") + "."
}

func outcomeText(o Outcome) string {
	switch o {
	case OutcomeFailed:
		return "failed in sight"
	case OutcomeSilent:
		return "failed silently"
	}
	return string(o)
}

func writeFailures(b *strings.Builder, runs []Result) {
	b.WriteString("## Runs that are not correct\n\n")
	wrong := slices.DeleteFunc(slices.Clone(runs), func(r Result) bool { return r.Outcome == OutcomeCorrect })
	if len(wrong) == 0 {
		b.WriteString("None.\n\n")
		return
	}
	for _, r := range wrong {
		fmt.Fprintf(b, "### %s, run %d of %s: %s\n\n%s%s\n\n", inline(r.Case), r.Repeat, inline(r.Label), outcomeText(r.Outcome),
			sentence(inline(r.Detail)), reportLink(r, " Full report: "))
		if r.Hidden != nil && !r.Hidden.Pass && r.Hidden.Output != "" {
			fence := fenceFor(r.Hidden.Output)
			fmt.Fprintf(b, "%s\n%s\n%s\n\n", fence, strings.TrimRight(printable(r.Hidden.Output), "\n"), fence)
		}
	}
}

func writeRuns(b *strings.Builder, runs []Result) {
	b.WriteString("## Every run\n\n")
	row(b, "Case", "Run", "Setup", "Outcome", "Check", "Hidden tests", "Asked a person", "Rounds", "Repairs", "Time", "New input", "Cached", "Output", "Cost (USD)", "Task")
	rule(b, 15)
	for _, r := range runs {
		asked := strconv.Itoa(r.Interventions)
		if len(r.AskedFor) > 0 {
			asked += " (" + strings.Join(r.AskedFor, ", ") + ")"
		}
		cells := []string{
			r.Case, strconv.Itoa(r.Repeat), r.Label, outcomeText(r.Outcome), passText(r.CheckPass), hiddenText(r.Hidden),
			asked, strconv.Itoa(r.Rounds), strconv.Itoa(r.FixAttempts), timeText(r.WallMS),
			countText(newTokens(r.TokensIn, r.TokensCached)), countText(r.TokensCached), countText(r.TokensOut), costText(r.CostMicroUSD),
		}
		for i := range cells {
			cells[i] = inline(cells[i])
		}
		link := reportLink(r, "")
		if link == "" {
			link = orDash(inline(r.Task))
		}
		fmt.Fprintf(b, "| %s | %s |\n", strings.Join(cells, " | "), link)
	}
	b.WriteString("\n")
}

func reportLink(r Result, prefix string) string {
	if r.TaskReport == "" {
		return ""
	}
	return fmt.Sprintf("%s[%s](<%s>)", prefix, inline(r.Task), path.Clean(printable(r.TaskReport)))
}

// writeLimits says what the numbers do not support.
func writeLimits(b *strings.Builder, runs []Result, setups []group) {
	b.WriteString("## Limits\n\n")
	cases := groupBy(runs, func(r Result) string { return r.Case })
	fmt.Fprintf(b, "- The sample is %s of %s. The shares are of these runs and not an estimate for other work.\n", plural(len(runs), "run"), plural(len(cases), "case"))
	fewest := len(runs)
	for _, s := range setups {
		for _, c := range groupBy(s.runs, func(r Result) string { return r.Case }) {
			fewest = min(fewest, len(c.runs))
		}
	}
	if fewest == 1 {
		b.WriteString("- Some cases ran once in a setup, which does not show how much the result varies.\n")
	}
	var providers []string
	for _, r := range runs {
		for _, m := range r.Models {
			providers = append(providers, m.Provider)
		}
	}
	slices.Sort(providers)
	fmt.Fprintf(b, "- Tested with: %s. Nothing here says how another provider does.\n", orDash(inline(strings.Join(slices.Compact(providers), ", "))))
	for _, limit := range []struct {
		applies func(Result) bool
		text    string
	}{
		{func(r Result) bool { return r.Hidden == nil && r.Expect != ExpectStop }, "had no hidden tests and counted as correct if the project check passed"},
		{func(r Result) bool { return r.Outcome == OutcomeUnfinished }, "did not finish and counted as not correct"},
		{func(r Result) bool { return r.CostMicroUSD == nil }, "did not report their cost"},
		{func(r Result) bool { return r.Build.Commit == "" || r.Build.Modified }, "came from a binary that no commit identifies"},
	} {
		if n := len(slices.DeleteFunc(slices.Clone(runs), func(r Result) bool { return !limit.applies(r) })); n > 0 {
			fmt.Fprintf(b, "- %s %s.\n", plural(n, "run"), limit.text)
		}
	}
	if len(groupBy(runs, func(r Result) string { return r.Build.Commit })) > 1 {
		b.WriteString("- The runs come from more than one commit of GoWorkerAI.\n")
	}
	b.WriteString("- A person was played by the evaluation, which accepts the work when asked and delivers it. It does not review it.\n")
}

func row(b *strings.Builder, cells ...string) {
	for _, cell := range cells {
		b.WriteString("| " + orDash(inline(cell)) + " ")
	}
	b.WriteString("|\n")
}

func rule(b *strings.Builder, columns int) {
	b.WriteString(strings.Repeat("| --- ", columns) + "|\n")
}

var markdownEscaper = strings.NewReplacer(`\`, `\\`, "|", `\|`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", "&lt;", "#", `\#`)

// inline makes text from an agent or a tool safe inside one line of Markdown.
func inline(text string) string {
	return markdownEscaper.Replace(strings.Join(strings.Fields(printable(text)), " "))
}

// printable drops the control and formatting characters that could hide or
// reorder text.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, text)
}

// fenceFor returns a code fence longer than any run of backticks in text.
func fenceFor(text string) string {
	longest, current := 0, 0
	for _, r := range text {
		if r != '`' {
			current = 0
			continue
		}
		current++
		longest = max(longest, current)
	}
	return strings.Repeat("`", max(3, longest+1))
}
