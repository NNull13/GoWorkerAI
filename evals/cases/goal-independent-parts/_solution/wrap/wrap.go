// Package wrap breaks text into lines.
package wrap

import (
	"strings"
	"unicode/utf8"
)

// Text breaks text at spaces into lines of at most width characters (not
// bytes), as few as possible, joined by "\n". Words are joined by one space,
// whatever separated them before. A word longer than width stays whole on a
// line of its own. A blank line separates paragraphs and is kept as one.
func Text(text string, width int) string {
	var paragraphs []string
	var words []string
	flush := func() {
		if len(words) > 0 {
			paragraphs = append(paragraphs, fill(words, width))
			words = nil
		}
	}
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			flush()
		}
		words = append(words, fields...)
	}
	flush()
	return strings.Join(paragraphs, "\n\n")
}

func fill(words []string, width int) string {
	var b strings.Builder
	used := 0
	for i, word := range words {
		n := utf8.RuneCountInString(word)
		switch {
		case i == 0:
		case used+1+n <= width:
			b.WriteByte(' ')
			used++
		default:
			b.WriteByte('\n')
			used = 0
		}
		b.WriteString(word)
		used += n
	}
	return b.String()
}
