// Package preview says in words what publishing a configuration would change.
package preview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest/compare"
)

// maxShown is how many characters of one value the text of a preview shows. The
// JSON has the values whole.
const maxShown = 120

// Text says in words what a publication would change.
func Text(preview client.ConfigPreview, repin bool) string {
	var b strings.Builder
	switch {
	case len(preview.Changes) == 0:
		fmt.Fprintf(&b, "Nothing changes: the active configuration %s is the same.\n", preview.Active)
	case preview.Active == "none":
		b.WriteString("No configuration is active yet, so all of this is new.\n")
	default:
		fmt.Fprintf(&b, "Changes compared with the active configuration %s:\n", preview.Active)
	}
	split := slices.IndexFunc(preview.Changes, func(change client.ConfigChange) bool { return !change.Permission })
	if split < 0 {
		split = len(preview.Changes)
	}
	lines := changeLines(preview.Changes[:split])
	for _, code := range preview.Authority {
		if !explained(code, preview.Changes[:split]) {
			lines = append(lines, Authority(code))
		}
	}
	if affected := affectedWorkflows(preview.Authority); affected != "" {
		lines = append(lines, "workflows affected: "+affected)
	}
	section(&b, "Permissions and rules", lines)
	section(&b, "Everything else", changeLines(preview.Changes[split:]))
	if len(preview.Stops) > 0 {
		fmt.Fprintf(&b, "\n%s\n", Stops(preview.Stops, repin))
	}
	return b.String()
}

func section(b *strings.Builder, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	b.WriteString("\n" + title + "\n")
	for _, line := range lines {
		b.WriteString("  " + line + "\n")
	}
}

// Stops names the unfinished tasks that a publication stops, or moves with a repin.
func Stops(stops []string, repin bool) string {
	names := strings.Join(stops, ", ")
	if repin {
		return "These unfinished tasks go on with the new configuration (--repin): " + names
	}
	return "These unfinished tasks stop before their next changed step: " + names + "\nTo take them along, publish with --repin. Or move one later with goworker repin TASK."
}

// explained reports whether a permission of changes says what an authority code
// stands for. Workflows have a line of their own.
func explained(code string, changes []client.ConfigChange) bool {
	kind, name, _ := strings.Cut(code, "/")
	if kind == "workflow" {
		return true
	}
	return slices.ContainsFunc(changes, func(change client.ConfigChange) bool {
		switch kind {
		case "dispatch":
			return change.Name == strings.TrimPrefix(name, "project/")
		case "rails":
			return change.Thing == compare.Rule || change.Thing == compare.Step
		case "webhooks":
			return change.Thing == compare.Webhooks
		}
		return change.Thing == kind && change.Name == name
	})
}

// affectedWorkflows names the workflows whose authority changes, with their projects.
func affectedWorkflows(codes []string) string {
	projects := make(map[string][]string)
	for _, code := range codes {
		if scope := strings.SplitN(code, "/", 3); len(scope) == 3 && scope[0] == "workflow" {
			projects[scope[1]] = append(projects[scope[1]], scope[2])
		}
	}
	var names []string
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		names = append(names, id+" (on "+strings.Join(projects[id], ", ")+")")
	}
	return strings.Join(names, ", ")
}

func changeLines(changes []client.ConfigChange) []string {
	lines := make([]string, len(changes))
	for i, change := range changes {
		lines[i] = changeLine(change)
	}
	return lines
}

// changeLine is a change in words, such as "profile dev, access: edit -> edit_and_run".
func changeLine(change client.ConfigChange) string {
	thing := change.Thing
	if change.Name != "" {
		thing += " " + path(change.Name)
	}
	if change.Within != "" {
		thing += " in " + path(change.Within)
	}
	if change.Workflow != "" {
		thing += " of workflow " + change.Workflow
	}
	if change.Project != "" {
		thing += " of project " + change.Project
	}
	before, after := decoded(change.Old), decoded(change.New)
	if before == nil && after == nil {
		return strings.TrimSuffix(thing+", "+path(change.Field), ", ") + ": changed, but it has a secret, so its value is not shown"
	}
	if change.Field == "" && change.Thing != compare.Rule && change.Thing != compare.Setting {
		if change.Kind == compare.Removed {
			return "removed " + thing
		}
		return change.Kind + " " + thing + ": " + contentWords(after)
	}
	if change.Field != "" {
		thing += ", " + path(change.Field)
	}
	line := thing + ": " + difference(before, after)
	if change.Secret && !strings.Contains(line, compare.NotShown) {
		line += " (part of it is a secret and is not shown)"
	}
	return line
}

// decoded reads a value of a change; nil is a value that is not there.
func decoded(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return string(raw)
	}
	return value
}

// difference puts an old value next to the new one. Long texts and lists show only
// what is not in both.
func difference(old, next any) string {
	before, wasText := old.(string)
	after, isText := next.(string)
	if wasText && isText && max(len(before), len(after)) > maxShown/2 {
		before, after = onlyDifferent(before, after)
		return shorten(strconv.Quote(before)) + " -> " + shorten(strconv.Quote(after))
	}
	oldList, wasList := old.([]any)
	newList, isList := next.([]any)
	if wasList && isList && len(valueWords(old))+len(valueWords(next)) > maxShown {
		var parts []string
		if gone := missingFrom(oldList, newList); len(gone) > 0 {
			parts = append(parts, "without "+shorten(valueWords(gone)))
		}
		if added := missingFrom(newList, oldList); len(added) > 0 {
			parts = append(parts, "with "+shorten(valueWords(added)))
		}
		if len(parts) == 0 {
			parts = append(parts, "the same entries in another order or number")
		}
		return "now " + strings.Join(parts, " and ")
	}
	return shorten(valueWords(old)) + " -> " + shorten(valueWords(next))
}

func missingFrom(list, other []any) []any {
	var missing []any
	for _, item := range list {
		text := valueWords(item)
		if !slices.ContainsFunc(other, func(o any) bool { return valueWords(o) == text }) {
			missing = append(missing, item)
		}
	}
	return missing
}

// onlyDifferent cuts what two texts start and end with, except a few
// characters that say where the difference is.
func onlyDifferent(old, next string) (before, after string) {
	const around = 20
	a, b := []rune(old), []rune(next)
	start, shorter := 0, min(len(a), len(b))
	for start < shorter && a[start] == b[start] {
		start++
	}
	end := 0
	for end < shorter-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	from, rest := max(0, start-around), max(0, end-around)
	cut := func(text []rune) string {
		out := string(text[from : len(text)-rest])
		if from > 0 {
			out = "…" + out
		}
		if rest > 0 {
			out += "…"
		}
		return out
	}
	return cut(a), cut(b)
}

// contentWords lists the fields of a thing that is new.
func contentWords(value any) string {
	object, ok := value.(map[string]any)
	if !ok {
		return shorten(valueWords(value))
	}
	var fields []string
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if key != "id" && key != "name" {
			fields = append(fields, plain(key)+" "+shorten(valueWords(object[key])))
		}
	}
	return strings.Join(fields, ", ")
}

// valueWords is a value of the configuration as a person reads it. Entries with
// a name are only named.
func valueWords(value any) string {
	switch value := value.(type) {
	case nil:
		return "not set"
	case bool:
		if value {
			return "yes"
		}
		return "no"
	case string:
		return plain(value)
	case []any:
		items := make([]string, len(value))
		for i, item := range value {
			items[i] = valueWords(item)
			if object, ok := item.(map[string]any); ok {
				for _, key := range []string{"id", "name", "path"} {
					if name, ok := object[key].(string); ok {
						items[i] = plain(name)
						break
					}
				}
			}
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		fields := make([]string, 0, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			fields = append(fields, plain(key)+" "+valueWords(value[key]))
		}
		return "{" + strings.Join(fields, ", ") + "}"
	}
	return fmt.Sprint(value)
}

var plainText = regexp.MustCompile(`^[\pL\pN_./:@*+=\[\]-]+$`)

// plain quotes a text that could be read as something else, or that has
// characters a terminal obeys.
func plain(text string) string {
	if text == compare.NotShown || plainText.MatchString(text) {
		return text
	}
	return strconv.Quote(text)
}

// path is the place of a change, which only needs quotes for what a terminal obeys.
func path(text string) string {
	if strings.ContainsFunc(text, func(r rune) bool { return !strconv.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}

// shorten says how much of a long text it leaves out.
func shorten(text string) string {
	runes := []rune(text)
	if len(runes) <= maxShown+20 {
		return text
	}
	return fmt.Sprintf("%s… (%d more characters)", string(runes[:maxShown]), len(runes)-maxShown)
}

// Authority says in words what a code of changed authority stands for.
func Authority(change string) string {
	kind, name, _ := strings.Cut(change, "/")
	switch kind {
	case "dispatch":
		if project, ok := strings.CutPrefix(name, "project/"); ok {
			return "project " + project + ": more tasks at once (max_parallel)"
		}
		return "more tasks at once (max_slots)"
	case "project":
		return "project " + name + ": its folder or its commands"
	case "profile":
		return "profile " + name + ": its agent tool or what it may do"
	case "workflow":
		workflow, project, _ := strings.Cut(name, "/")
		return "flow " + workflow + " in project " + project + ": its steps or who does them"
	case "trigger":
		return "trigger " + name + ": what starts work by itself"
	case "rails":
		scope := strings.SplitN(name, "/", 3)
		if len(scope) < 3 {
			return change
		}
		return "flow " + scope[0] + " in project " + scope[1] + ": the rule " + scope[2] + " allows more"
	case "webhooks":
		return "webhooks: who can reach them (" + name + ")"
	}
	return change
}
