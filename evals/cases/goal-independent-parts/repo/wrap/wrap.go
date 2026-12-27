// Package wrap breaks text into lines.
package wrap

// Text breaks text at spaces into lines of at most width characters (not
// bytes), as few as possible, joined by "\n". Words are joined by one space,
// whatever separated them before. A word longer than width stays whole on a
// line of its own. A blank line separates paragraphs and is kept as one.
func Text(text string, width int) string {
	panic("not implemented")
}
