package eval

import (
	"fmt"
	"io"
	"strconv"
	"time"
)

// progress prints one line per run as it ends, because an evaluation can take
// hours, and the totals at the end.
type progress struct {
	out   io.Writer
	width int // of the case column
	runs  []Result
}

func newProgress(out io.Writer, cases []Case) *progress {
	p := &progress{out: out, width: len("TOTAL")}
	for _, c := range cases {
		p.width = max(p.width, len(c.Name))
	}
	p.line("CASE", "RUN", "OUTCOME", "CHECK", "HIDDEN", "ASKED", "ROUNDS", "FIXES", "TOKENS IN", "TOKENS OUT", "COST USD", "TIME")
	return p
}

func (p *progress) line(columns ...string) {
	fmt.Fprintf(p.out, "%-*s  %4s  %-14s  %-5s  %-6s  %5s  %6s  %5s  %10s  %10s  %9s  %s\n", p.width,
		columns[0], columns[1], columns[2], columns[3], columns[4], columns[5], columns[6], columns[7], columns[8], columns[9], columns[10], columns[11])
}

func (p *progress) add(r Result) {
	p.runs = append(p.runs, r)
	p.line(r.Case, strconv.Itoa(r.Repeat), string(r.Outcome), passText(r.CheckPass), hiddenText(r.Hidden),
		strconv.Itoa(r.Interventions), strconv.Itoa(r.Rounds), strconv.Itoa(r.FixAttempts),
		countText(r.TokensIn), countText(r.TokensOut), costText(r.CostMicroUSD), timeText(r.WallMS))
}

func (p *progress) total() {
	t := totalsOf(p.runs)
	hidden := "-"
	if t.hidden > 0 {
		hidden = fmt.Sprintf("%d/%d", t.hiddenPassed, t.hidden)
	}
	p.line("TOTAL", strconv.Itoa(t.runs), fmt.Sprintf("%d/%d correct", t.outcomes[OutcomeCorrect], t.runs), "", hidden,
		strconv.Itoa(t.interventions), strconv.Itoa(t.rounds), strconv.Itoa(t.repairs),
		countText(t.tokensIn), countText(t.tokensOut), costText(t.cost), timeText(t.wallMS))
}

func passText(pass bool) string {
	if pass {
		return "pass"
	}
	return "fail"
}

func hiddenText(h *HiddenCheck) string {
	if h == nil {
		return "-"
	}
	return passText(h.Pass)
}

// countText returns "?" for an unknown count.
func countText(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}

func costText(micro *int64) string {
	if micro == nil {
		return "?"
	}
	return strconv.FormatFloat(float64(*micro)/1e6, 'f', 4, 64)
}

func timeText(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d >= time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(100 * time.Millisecond).String()
}
