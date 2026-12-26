package compare

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// unwatched are the keys whose lists say nothing about a bad paste.
var unwatched = []string{"input_schema", "sample", "examples", "files"}

// Repeated warns about what a snapshot has twice, as after a bad paste: members,
// tools or steps that are the same under another name, and lists that repeat
// part of themselves. All of it is valid, so nothing is refused.
func Repeated(snapshot []byte) ([]string, error) {
	doc, err := document(snapshot)
	if err != nil {
		return nil, err
	}
	var warnings []string
	members, names := entries("team", doc["team"])
	for _, same := range sameEntries(members, names, "max_parallel") {
		warnings = append(warnings, "members "+strings.Join(same, " and ")+" are the same: check that both are meant")
	}
	tools, names := entries("tools", doc["tools"])
	names = slices.DeleteFunc(names, func(name string) bool { return tools[name].(map[string]any)["kind"] == "hub" })
	for _, same := range sameEntries(tools, names, "name", "description") {
		warnings = append(warnings, "tools "+strings.Join(same, " and ")+" are the same: check that both are meant")
	}
	return append(warnings, repeatedIn("", "", doc)...), nil
}

// repeatedIn warns about the lists below value, which is key of its parent.
func repeatedIn(path, key string, value any) []string {
	var warnings []string
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			if !slices.Contains(unwatched, name) {
				warnings = append(warnings, repeatedIn(joinPath(path, name), name, value[name])...)
			}
		}
	case []any:
		switch key {
		case "steps":
			steps, ids := entries(key, value)
			// Checks and approvals have little to tell them apart, and a
			// workflow often has several.
			ids = slices.DeleteFunc(ids, func(id string) bool {
				kind := steps[id].(map[string]any)["type"]
				return kind == "check" || kind == "approval"
			})
			for _, same := range sameEntries(steps, ids, "id") {
				warnings = append(warnings, path+": steps "+strings.Join(same, " and ")+" are the same: check that both are meant")
			}
		case "argv", "args":
			// A command can have an argument twice, but not two in a row.
			if at := repeatedPair(value); at > 0 {
				warnings = append(warnings, fmt.Sprintf("%s repeats part of itself from entry %d on: check that it is meant", path, at+1))
			}
		default:
			if first, again, ok := repeatedEntry(value); ok {
				warnings = append(warnings, fmt.Sprintf("%s has the same entry at %d and %d: check that it is meant", path, first+1, again+1))
			}
		}
		for i, item := range value {
			place := indexPath(path, i)
			if object, ok := item.(map[string]any); ok && listKeys[key] != "" {
				if id, ok := object[listKeys[key]].(string); ok {
					place = path + "[" + id + "]"
				}
			}
			warnings = append(warnings, repeatedIn(place, "", item)...)
		}
	}
	return warnings
}

// sameEntries groups the entries that are equal except for the ignored fields.
func sameEntries(byID map[string]any, ids []string, ignored ...string) [][]string {
	content := func(id string) map[string]any {
		object, _ := byID[id].(map[string]any)
		object = maps.Clone(object)
		for _, field := range ignored {
			delete(object, field)
		}
		return object
	}
	var groups [][]string
	for _, id := range ids {
		i := slices.IndexFunc(groups, func(group []string) bool { return reflect.DeepEqual(content(group[0]), content(id)) })
		if i < 0 {
			groups = append(groups, []string{id})
			continue
		}
		groups[i] = append(groups[i], id)
	}
	return slices.DeleteFunc(groups, func(group []string) bool { return len(group) < 2 })
}

// repeatedEntry returns the first entry of list that it has again.
func repeatedEntry(list []any) (first, again int, found bool) {
	for again := range list {
		if first := slices.IndexFunc(list[:again], func(other any) bool { return reflect.DeepEqual(other, list[again]) }); first >= 0 {
			return first, again, true
		}
	}
	return 0, 0, false
}

// repeatedPair returns where two entries in a row come again, or 0.
func repeatedPair(list []any) int {
	for again := 2; again+1 < len(list); again++ {
		for first := 0; first+2 <= again; first++ {
			if list[first] == list[again] && list[first+1] == list[again+1] {
				return again
			}
		}
	}
	return 0
}
