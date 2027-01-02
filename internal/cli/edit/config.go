package edit

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// section returns the entries of a section, such as team, and makes it if needed.
func section(config Document, name string) Document {
	entries, _ := config[name].(Document)
	if entries == nil {
		entries = Document{}
		config[name] = entries
	}
	return entries
}

// entry returns an entry of a section, or an error that names the ones there are.
func entry(config Document, in, noun, name string) (Document, error) {
	entries, _ := config[in].(Document)
	if found, ok := entries[name].(Document); ok {
		return found, nil
	}
	return nil, missing(noun, name, slices.Sorted(maps.Keys(entries)))
}

func missing(noun, name string, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("there is no %s %s, and no other yet", noun, name)
	}
	return fmt.Errorf("there is no %s %s; there is: %s", noun, name, strings.Join(names, ", "))
}

// newEntry refuses a name that is taken.
func newEntry(config Document, in, noun, name string) error {
	if _, err := entry(config, in, noun, name); err == nil {
		return fmt.Errorf("there is already a %s %s: change it with set", noun, name)
	}
	return nil
}

// removeEntry takes an entry out, and the section too when nothing is left in it.
func removeEntry(config Document, in, name string) {
	entries, _ := config[in].(Document)
	delete(entries, name)
	if len(entries) == 0 {
		delete(config, in)
	}
}

// Names lists the entries of a section in order.
func Names(config Document, in string) []string {
	entries, _ := config[in].(Document)
	return slices.Sorted(maps.Keys(entries))
}

// Entry returns an entry of a section to show it.
func Entry(config Document, in, noun, name string) (Document, error) {
	return entry(config, in, noun, name)
}

// Definition takes the definition of one entry out of a document: the document
// itself, or the entry with that name, or the only one, of a whole configuration.
func Definition(d Document, in, name string) (Document, error) {
	entries, ok := d[in].(Document)
	if !ok {
		return d, nil
	}
	if found, ok := entries[name].(Document); ok {
		return found, nil
	}
	if names := Names(d, in); len(names) == 1 {
		if only, ok := entries[names[0]].(Document); ok {
			return only, nil
		}
	}
	return nil, fmt.Errorf("the file has several %s and none is %s", in, name)
}

// freeName is name, or name with the first number that nobody has.
func freeName(name string, taken Document) string {
	free := name
	for n := 2; taken[free] != nil; n++ {
		free = name + "-" + strconv.Itoa(n)
	}
	return free
}

func text(value any) string {
	out, _ := value.(string)
	return out
}

// eachStep calls visit for every step of a list, with those inside branches and paths.
func eachStep(steps any, visit func(Document)) {
	list, _ := steps.([]any)
	for _, item := range list {
		step, ok := item.(Document)
		if !ok {
			continue
		}
		visit(step)
		for _, group := range []string{"branches", "paths"} {
			groups, _ := step[group].([]any)
			for _, g := range groups {
				if inner, ok := g.(Document); ok {
					eachStep(inner["steps"], visit)
				}
			}
		}
		if otherwise, ok := step["else"].(Document); ok {
			eachStep(otherwise["steps"], visit)
		}
	}
}

// eachOf calls visit for every entry of a section, in order.
func eachOf(config Document, in string, visit func(name string, entry Document)) {
	entries, _ := config[in].(Document)
	for _, name := range Names(config, in) {
		if found, ok := entries[name].(Document); ok {
			visit(name, found)
		}
	}
}

// removeText takes a text out of a list field, and the field when nothing is left.
func removeText(object Document, field, value string) {
	items, _ := object[field].([]any)
	items = slices.DeleteFunc(items, func(item any) bool { return item == any(value) })
	if object[field] = items; len(items) == 0 {
		delete(object, field)
	}
}

// Same reports whether two documents say the same.
func Same(a, b Document) bool { return reflect.DeepEqual(a, b) }
