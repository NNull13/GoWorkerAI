// Package compare says in what two configurations differ, and what one has twice.
// It reads the canonical JSON of package manifest.
package compare

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Kinds of a Change.
const (
	Added   = "added"
	Removed = "removed"
	Changed = "changed"
)

// Things that a Change is about.
const (
	Tool     = "tool"
	Project  = "project"
	Profile  = "profile"
	Member   = "member"
	Workflow = "workflow"
	Step     = "step"
	Trigger  = "trigger"
	Skill    = "skill"
	Rule     = "rule"
	Webhooks = "webhooks"
	Setting  = "setting"
)

// Change is one difference between two configurations.
type Change struct {
	Kind  string
	Thing string
	// Name is the ID of the thing, or the path of a rule or a setting.
	Name string
	// Workflow is where a step or a rule is, and Project where a rule is. A rule
	// with neither is for all the work.
	Workflow string
	Project  string
	// Within says where a step inside another one is, such as "branch api of step split".
	Within string
	// Field is the path of what changed in the thing. It is empty when the whole
	// thing was added or removed, and for a rule or a setting.
	Field string
	// Old and New are JSON values without their secrets. Old is missing for
	// what was added and New for what was removed.
	Old json.RawMessage
	New json.RawMessage
	// Secret says that Old and New leave out a secret. Both are missing when
	// nothing else changed.
	Secret bool
}

// sections are the top-level keys that hold things by ID, in the order of the changes.
var sections = []struct{ key, thing string }{
	{"tools", Tool}, {"projects", Project}, {"profiles", Profile}, {"team", Member},
	{"workflows", Workflow}, {"triggers", Trigger}, {"skills", Skill},
}

// listKeys are the lists whose entries have an ID, and the field that holds it.
var listKeys = map[string]string{"tools": "name", "steps": "id", "branches": "name", "paths": "name", "fields": "name", "files": "path"}

// Changes lists what next changes compared with prior, both canonical
// snapshots. An empty prior has nothing, so everything in next is new.
// holdsSecret reports whether a text has a secret in it: such a text is left
// out of the changes.
func Changes(prior, next []byte, holdsSecret func(string) bool) ([]Change, error) {
	before, err := document(prior)
	if err != nil {
		return nil, err
	}
	after, err := document(next)
	if err != nil {
		return nil, err
	}
	c := comparison{holdsSecret: holdsSecret}
	for _, section := range sections {
		c.things(section.key, Change{Thing: section.thing}, before[section.key], after[section.key])
		delete(before, section.key)
		delete(after, section.key)
	}
	c.nested(Change{Thing: Rule}, "", before["rails"], after["rails"])
	if !reflect.DeepEqual(before["webhooks"], after["webhooks"]) {
		c.thing(Change{Thing: Webhooks}, before["webhooks"], after["webhooks"])
	}
	for _, key := range []string{"rails", "webhooks", "apiVersion"} {
		delete(before, key)
		delete(after, key)
	}
	c.nested(Change{Thing: Setting}, "", before, after)
	return c.changes, c.err
}

// document reads a snapshot. An empty one has nothing.
func document(data []byte) (map[string]any, error) {
	doc := map[string]any{}
	if len(data) == 0 {
		return doc, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("read the configuration: %w", err)
	}
	return doc, nil
}

// comparison collects the changes. Its methods take a Change that says where
// they are.
type comparison struct {
	holdsSecret func(string) bool
	changes     []Change
	err         error
}

// things compares a map or a list whose entries have an ID.
func (c *comparison) things(key string, at Change, old, next any) {
	before, oldOrder := entries(key, old)
	after, newOrder := entries(key, next)
	for _, id := range newOrder {
		if !reflect.DeepEqual(before[id], after[id]) {
			at.Name = id
			c.thing(at, before[id], after[id])
		}
	}
	for _, id := range oldOrder {
		if after[id] == nil {
			at.Name = id
			c.thing(at, before[id], nil)
		}
	}
}

// thing compares one thing with an ID, where nil is a thing that is not there.
func (c *comparison) thing(at Change, old, next any) {
	if old == nil || next == nil {
		c.add(at, "", old, next)
		return
	}
	c.nested(at, "", old, next)
}

// nested compares the fields of an object, at field in the thing.
func (c *comparison) nested(at Change, field string, old, next any) {
	before, _ := old.(map[string]any)
	after, _ := next.(map[string]any)
	keys := make(map[string]bool, len(before)+len(after))
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if !reflect.DeepEqual(before[key], after[key]) {
			c.field(at, field, key, before[key], after[key])
		}
	}
}

func (c *comparison) field(at Change, parent, key string, old, next any) {
	path := joinPath(parent, key)
	_, wasObject := old.(map[string]any)
	_, isObject := next.(map[string]any)
	_, wasList := old.([]any)
	_, isList := next.([]any)
	hasIDs := (wasList || isList) && listKeys[key] != ""
	switch {
	case key == "steps" && hasIDs && (at.Thing == Workflow || at.Thing == Step):
		steps := Change{Thing: Step, Workflow: at.Workflow, Within: within(at, parent)}
		if at.Thing == Workflow {
			steps.Workflow = at.Name
		}
		c.things(key, steps, old, next)
		c.order(at, path, key, old, next)
	case key == "rails" && parent == "" && at.Thing == Workflow:
		c.nested(Change{Thing: Rule, Workflow: at.Name}, "", old, next)
	case key == "rails" && parent == "" && at.Thing == Project:
		c.nested(Change{Thing: Rule, Project: at.Name}, "", old, next)
	case wasObject && isObject, at.Thing == Rule && (wasObject || isObject):
		c.nested(at, path, old, next)
	case hasIDs && (at.Thing == Step || at.Thing == Skill):
		before, oldOrder := entries(key, old)
		after, newOrder := entries(key, next)
		for _, id := range newOrder {
			entry := path + "[" + id + "]"
			if before[id] == nil {
				c.add(at, entry, nil, after[id])
				continue
			}
			c.nested(at, entry, before[id], after[id])
		}
		for _, id := range oldOrder {
			if after[id] == nil {
				c.add(at, path+"["+id+"]", before[id], nil)
			}
		}
		c.order(at, path, key, old, next)
	default:
		c.add(at, path, old, next)
	}
}

// within says where the steps of a step are, from the path of their list, such as branches[api].
func within(at Change, parent string) string {
	if at.Thing != Step {
		return ""
	}
	place := parent
	if id, ok := strings.CutPrefix(parent, "branches["); ok {
		place = "branch " + strings.TrimSuffix(id, "]")
	} else if id, ok := strings.CutPrefix(parent, "paths["); ok {
		place = "path " + strings.TrimSuffix(id, "]")
	} else if parent == "else" {
		place = "the else path"
	}
	place += " of step " + at.Name
	if at.Within != "" {
		place += ", " + at.Within
	}
	return place
}

// order reports the entries of a list that changed places among themselves.
func (c *comparison) order(at Change, path, key string, old, next any) {
	before, oldOrder := entries(key, old)
	after, newOrder := entries(key, next)
	stay := func(other map[string]any) func(string) bool {
		return func(id string) bool { return other[id] == nil }
	}
	oldOrder = slices.DeleteFunc(oldOrder, stay(after))
	newOrder = slices.DeleteFunc(newOrder, stay(before))
	if !slices.Equal(oldOrder, newOrder) {
		c.add(at, path+" order", oldOrder, newOrder)
	}
}

// entries returns the entries of a map or a list by ID, and the IDs in order.
func entries(key string, value any) (byID map[string]any, order []string) {
	if object, ok := value.(map[string]any); ok {
		return object, slices.Sorted(maps.Keys(object))
	}
	list, _ := value.([]any)
	byID = make(map[string]any, len(list))
	for _, item := range list {
		object, _ := item.(map[string]any)
		id, _ := object[listKeys[key]].(string)
		if byID[id] == nil {
			order = append(order, id)
		}
		byID[id] = item
	}
	return byID, order
}

// add records a difference between two values, where nil is one that is not there.
func (c *comparison) add(at Change, field string, old, next any) {
	switch {
	case old == nil:
		at.Kind = Added
	case next == nil:
		at.Kind = Removed
	default:
		at.Kind = Changed
	}
	at.Field = field
	if at.Thing == Rule || at.Thing == Setting {
		at.Name, at.Field = field, ""
	}
	r := redaction{holdsSecret: c.holdsSecret}
	// The value of an input is as secret as the name of the input says.
	path := strings.TrimSuffix(field, ".value")
	key := path[strings.LastIndex(path, ".")+1:]
	old, next = r.value(key, old), r.value(key, next)
	at.Secret = r.hid
	if !reflect.DeepEqual(old, next) {
		at.Old, at.New = c.encode(old), c.encode(next)
	}
	c.changes = append(c.changes, at)
}

func (c *comparison) encode(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		c.err = err
	}
	return data
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func indexPath(base string, i int) string { return base + "[" + strconv.Itoa(i) + "]" }
