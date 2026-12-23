package hub

import (
	"regexp"
	"slices"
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

// failureMark matches the lines with which a test runner names a failed test, or
// go a package that does not compile.
var failureMark = regexp.MustCompile(`^\s*(--- FAIL|not ok\b|✗|✕|●|panic:)|^# \S+( \[\S+\])?\s*$`)

// failureLine matches the lines that may report a failure in any other output,
// such as `file.c:3:1: message`.
var failureLine = regexp.MustCompile(`(?i)\b(fail|failed|failure|error|panic|fatal|exception|traceback)\b|^\s*\S+\.\w+:\d+:`)

// Headings of the two parts of an output that leaves out lines that report a failure.
const (
	failureHeading = "Lines that report a failure:\n"
	endHeading     = "End of the output:\n"
)

// checkBody returns what the check printed, from its log.
func (h *Hub) checkBody(rel string) string {
	_, body, _ := strings.Cut(h.checkLog(rel), "\n---\n")
	return body
}

// keepOutput returns the output to keep with a failed check whose log is rel.
// The end of the output is not enough when the check goes on printing after a
// failure, so the lines that report one go first, in at most half of
// process.OutputLimit, and the end takes the rest.
func (h *Hub) keepOutput(rel, output string) string {
	body := h.checkBody(rel)
	if len(body) <= process.OutputLimit {
		return output
	}
	room := process.OutputLimit/2 - len(failureHeading) - len("\n") - len(endHeading)
	found := failureExcerpt(body[:len(body)-process.TailLimit], room)
	if found == "" {
		return output
	}
	head := failureHeading + found + "\n" + endHeading
	return head + process.Clip(output, process.OutputLimit-len(head))
}

// repairOutput returns what a repair sees of a failed check: the end of the
// output and, when it is long, the lines before it that report a failure, up
// to failureLimit.
func (h *Hub) repairOutput(failed *checkFailure) string {
	end := failed.Output
	if _, after, found := strings.Cut(end, "\n"+endHeading); found && strings.HasPrefix(end, failureHeading) {
		end = after
	}
	body := h.checkBody(failed.Log)
	if len(body) <= process.OutputLimit {
		return end
	}
	found := failureExcerpt(body[:len(body)-process.TailLimit], failureLimit)
	if found == "" {
		return end
	}
	return failureHeading + found + "\n" + endHeading + end
}

// failureExcerpt returns the lines of output that report a failure, each with
// the ones that follow it, in their order and up to limit bytes. The lines that
// certainly report one choose first, and the ones that only may take the rest.
func failureExcerpt(output string, limit int) string {
	const gap = "…\n"
	lines := slices.Collect(strings.Lines(output))
	keep := make([]bool, len(lines))
	for _, reports := range []*regexp.Regexp{failureMark, failureLine} {
		for i, line := range lines {
			if keep[i] || !reports.MatchString(line) {
				continue
			}
			limit -= len(gap)
			for j := i; j < min(i+failureLines, len(lines)) && !keep[j]; j++ {
				if len(lines[j]) > failureLineLimit {
					lines[j] = strings.ToValidUTF8(lines[j][:failureLineLimit], "") + gap
				}
				if limit -= len(lines[j]); limit < 0 {
					break
				}
				keep[j] = true
			}
			if limit < 0 {
				break
			}
		}
	}
	var excerpt strings.Builder
	for i, line := range lines {
		if !keep[i] {
			continue
		}
		if excerpt.Len() > 0 && !keep[i-1] {
			excerpt.WriteString(gap)
		}
		excerpt.WriteString(line)
	}
	return excerpt.String()
}
