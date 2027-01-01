package delivery

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Subject names the work of a task in one line.
func Subject(task tasks.Task) string { return deliverySubject(task) }

// deliverySubject names the work of task in at most 72 characters: by its
// summary, else by its main text. It is the whole commit message, so the
// shared history shows no board or task ID; the events link both ways.
func deliverySubject(task tasks.Task) string {
	var inputs map[string]any
	_ = json.Unmarshal(task.Inputs, &inputs)
	subject := printableLine(tasks.FirstLine(inputs["summary"]))
	if subject == "" {
		_, text := tasks.MainText(inputs)
		subject = printableLine(text)
	}
	if subject == "" {
		subject = task.WorkflowTitle() + ": task " + task.ID
	}
	if runes := []rune(subject); len(runes) > 72 {
		subject = strings.TrimSpace(string(runes[:72]))
	}
	return subject
}

// printableLine replaces control and bidirectional formatting characters with
// spaces and collapses the spaces. Task text can come from an issue or a
// trigger: escape sequences would repaint the terminals that show the commit,
// bidi marks would reorder what they show, and Git refuses a NUL byte.
func printableLine(text string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, text)), " ")
}
