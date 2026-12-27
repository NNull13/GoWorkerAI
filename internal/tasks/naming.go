package tasks

import (
	"maps"
	"slices"
	"strings"
)

// mainTextKeys are the inputs a task is named by when it has no summary, in
// the order clients try them.
var mainTextKeys = []string{"brief", "issue", "title", "goal", "prompt", "request"}

// MainText returns the main text input of a task and its first non-blank line,
// which names a task without a summary. Without a summary, any other text input
// but board_id counts too, in name order. Both are empty when no input is text.
func MainText(inputs map[string]any) (key, line string) {
	keys := mainTextKeys
	if FirstLine(inputs["summary"]) == "" {
		keys = slices.Concat(keys, slices.Sorted(maps.Keys(inputs)))
	}
	for _, key := range keys {
		if line := FirstLine(inputs[key]); line != "" && key != "board_id" {
			return key, line
		}
	}
	return "", ""
}

// FirstLine returns the first non-blank line of a text input, or "" for any
// other value.
func FirstLine(value any) string {
	text, _ := value.(string)
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
