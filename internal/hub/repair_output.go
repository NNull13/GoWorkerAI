package hub

import (
	"regexp"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

const (
	// failureLimit bounds what repairOutput adds before the end of the output.
	failureLimit = 8 << 10
	// failureLines is how many lines go with each one that reports a failure.
	failureLines = 8
	// failureLineLimit bounds each of those lines.
	failureLineLimit = 512
)

// failureLine matches the lines with which test runners, compilers and
// linters report a failure.
var failureLine = regexp.MustCompile(`(?i)\b(fail|failed|failure|error|panic|fatal|exception|traceback)\b|^\s*(not ok|✗|✕|●)`)

// repairOutput returns what a repair sees of a failed check. The end of the
// output is not enough when the check goes on printing after a failure, so the
// lines that report one go first, from the log.
func (h *Hub) repairOutput(failed *checkFailure) string {
	_, body, _ := strings.Cut(h.checkLog(failed.Log), "\n---\n")
	if len(body) <= process.OutputLimit {
		return failed.Output
	}
	found := failureExcerpt(body[:len(body)-process.TailLimit])
	if found == "" {
		return failed.Output
	}
	return "Lines that report a failure:\n" + found + "\nEnd of the output:\n" + failed.Output
}

// failureExcerpt returns the lines of output that report a failure, each with
// the ones that follow it, up to failureLimit bytes.
func failureExcerpt(output string) string {
	var excerpt strings.Builder
	pending, skipped := 0, false
	for line := range strings.Lines(output) {
		if failureLine.MatchString(line) {
			pending = failureLines
		}
		if pending == 0 {
			skipped = true
			continue
		}
		pending--
		if len(line) > failureLineLimit {
			line = strings.ToValidUTF8(line[:failureLineLimit], "") + "…\n"
		}
		if excerpt.Len()+len(line) > failureLimit {
			break
		}
		if skipped && excerpt.Len() > 0 {
			excerpt.WriteString("…\n")
		}
		skipped = false
		excerpt.WriteString(line)
	}
	return excerpt.String()
}
