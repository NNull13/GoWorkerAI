// Package edit changes one part of a configuration at a time, as a person or an
// agent names it on the command line. It works on the JSON of the document and
// leaves checking the result to the manifest package.
package edit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// Document is a configuration, or a part of it, as its JSON has it: an object is
// a map, a list is a slice of any, and a number is a json.Number.
type Document = map[string]any

// Read reads the JSON of a configuration.
func Read(data []byte) (Document, error) {
	var d Document
	if err := decodeNumbers(data, &d); err != nil {
		return nil, fmt.Errorf("read the configuration: %w", err)
	}
	return d, nil
}

func decodeNumbers(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(into)
}

// ReadDefinition reads a definition in YAML or JSON.
func ReadDefinition(data []byte) (Document, error) {
	value, err := readYAML(string(data))
	if err != nil {
		return nil, err
	}
	d, ok := value.(Document)
	if !ok {
		return nil, errors.New("the definition is not an object with fields")
	}
	return d, nil
}

// readYAML reads YAML, or the JSON that it includes, as a document has it.
func readYAML(text string) (any, error) {
	var value any
	if err := yaml.Unmarshal([]byte(text), &value); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("the names of the fields must be text: %w", err)
	}
	var out any
	err = decodeNumbers(raw, &out)
	return out, err
}

// Operations of a change.
const (
	opSet    = "="
	opAdd    = "+="
	opRemove = "-="
)

// Change is one FIELD=VALUE of the command line. FIELD+=VALUE adds to a list,
// FIELD-=VALUE takes out of it, and FIELD= removes the field.
type Change struct {
	Path, Op, Value string
}

var changeForm = regexp.MustCompile(`(?s)^([A-Za-z_][\w.-]*?)([+-]?=)(.*)$`)

// ParseChange reads FIELD=VALUE. It reports false when arg is not a change.
func ParseChange(arg string) (Change, bool) {
	m := changeForm.FindStringSubmatch(arg)
	if len(m) == 0 || strings.HasSuffix(m[1], ".") {
		return Change{}, false
	}
	return Change{Path: m[1], Op: m[2], Value: m[3]}, true
}

// first is the first name of the path.
func (c Change) first() string {
	name, _, _ := strings.Cut(c.Path, ".")
	return name
}

// SetFields changes fields of the whole configuration.
func SetFields(config Document, changes []Change) error {
	return setFields(config, manifest.DocumentType(), "the configuration", changes)
}

// setFields changes fields of an object of type t. what names the object in an error.
func setFields(object Document, t reflect.Type, what string, changes []Change) error {
	for _, c := range changes {
		if _, err := (&walk{Change: c, what: what}).apply(object, t, c.Path, ""); err != nil {
			return err
		}
	}
	return nil
}

// sectionType is the type of the entries of a section of the configuration.
func sectionType(section string) reflect.Type {
	return fieldsOf(manifest.DocumentType())[section].Elem()
}

// walk follows the path of a change down to its field.
type walk struct {
	Change
	what string
}

var rawMessage = reflect.TypeFor[json.RawMessage]()

// apply returns value, of type t, with the change made in rest, the part of the
// path that is still to follow. A nil value is an absent one.
func (w *walk) apply(value any, t reflect.Type, rest, at string) (any, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if rest == "" {
		return w.changed(value, t)
	}
	if t == rawMessage {
		t = reflect.TypeFor[any]()
	}
	switch {
	case t.Kind() == reflect.Struct:
		name, next, _ := strings.Cut(rest, ".")
		fields := fieldsOf(t)
		field, ok := fields[name]
		if !ok {
			return nil, unknownField(w.named(at), name, slices.Sorted(maps.Keys(fields)))
		}
		return w.applyEntry(value, name, field, next, at)
	case t.Kind() == reflect.Map, t.Kind() == reflect.Interface:
		entries, _ := value.(Document)
		name, next := entryName(rest, slices.Collect(maps.Keys(entries)))
		entry := t
		if t.Kind() == reflect.Map {
			entry = t.Elem()
		}
		return w.applyEntry(value, name, entry, next, at)
	case t.Kind() == reflect.Slice && keyOf(t.Elem()) != "":
		return w.applyItem(value, t.Elem(), rest, at)
	default:
		return nil, fmt.Errorf("%s has no fields", w.named(at))
	}
}

// named is how an error calls the field at a path, or the object itself.
func (w *walk) named(at string) string {
	if at == "" {
		return w.what
	}
	return at
}

func unknownField(where, name string, fields []string) error {
	return fmt.Errorf("%s has no field %q; it has: %s", where, name, strings.Join(fields, ", "))
}

// applyEntry changes an entry of an object. An object that is left empty goes too.
func (w *walk) applyEntry(value any, name string, t reflect.Type, rest, at string) (any, error) {
	object, ok := value.(Document)
	if value != nil && !ok {
		return nil, fmt.Errorf("%s has no fields", w.named(at))
	}
	if object == nil {
		object = Document{}
	}
	entry, err := w.apply(object[name], t, rest, join(at, name))
	if err != nil {
		return nil, err
	}
	if entry != nil {
		object[name] = entry
		return object, nil
	}
	delete(object, name)
	if len(object) == 0 {
		return nil, nil
	}
	return object, nil
}

// applyItem changes an item of a list whose items have a name. A new name adds an item.
func (w *walk) applyItem(value any, t reflect.Type, rest, at string) (any, error) {
	items, _ := value.([]any)
	names := namesOf(items, t)
	name, next := entryName(rest, names)
	i := slices.Index(names, name)
	if n, err := strconv.Atoi(name); i < 0 && err == nil && n < len(items) {
		i = n
	}
	if i < 0 {
		if w.Value == "" {
			return nil, fmt.Errorf("%s has no %q", w.named(at), name)
		}
		items, i = append(items, Document{keyOf(t): name}), len(items)
	}
	item, err := w.apply(items[i], t, next, join(at, name))
	if err != nil {
		return nil, err
	}
	if item == nil {
		items = slices.Delete(items, i, i+1)
	} else {
		items[i] = item
	}
	if len(items) == 0 {
		return nil, nil
	}
	return items, nil
}

// entryName takes the name of an entry from a path. A name can have dots, as
// task.submit does, so the longest one that exists wins.
func entryName(path string, names []string) (name, rest string) {
	name, rest, _ = strings.Cut(path, ".")
	for _, known := range names {
		if len(known) > len(name) && (path == known || strings.HasPrefix(path, known+".")) {
			name, rest = known, strings.TrimPrefix(strings.TrimPrefix(path, known), ".")
		}
	}
	return name, rest
}

func join(at, name string) string {
	if at == "" {
		return name
	}
	return at + "." + name
}

// changed returns the new value of the field at the end of the path, or nil to remove it.
func (w *walk) changed(current any, t reflect.Type) (any, error) {
	if w.Op == opSet {
		if w.Value == "" {
			return nil, nil
		}
		return w.parse(current, t)
	}
	if t.Kind() != reflect.Slice {
		return nil, fmt.Errorf("%s is not a list: use %s=", w.Path, w.Path)
	}
	items, _ := current.([]any)
	if w.Op == opRemove {
		return w.without(items, t.Elem())
	}
	added, err := w.parse(nil, t)
	if err != nil {
		return nil, err
	}
	names := namesOf(items, t.Elem())
	for _, item := range added.([]any) {
		name := nameOf(item, t.Elem())
		if name != "" && slices.Contains(names, name) {
			if _, plain := item.(string); !plain {
				return nil, fmt.Errorf("%s already has %q", w.Path, name)
			}
			continue
		}
		items = append(items, item)
	}
	return items, nil
}

// without takes the named items out of a list.
func (w *walk) without(items []any, t reflect.Type) (any, error) {
	for _, name := range commaList(w.Value) {
		i := slices.Index(namesOf(items, t), name)
		if i < 0 {
			return nil, fmt.Errorf("%s has no %q", w.Path, name)
		}
		items = slices.Delete(items, i, i+1)
	}
	if len(items) == 0 {
		return nil, nil
	}
	return items, nil
}

// parse reads the text of a value of type t. What the type does not settle is YAML.
func (w *walk) parse(current any, t reflect.Type) (any, error) {
	text := w.Value
	flow := strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")
	switch {
	case t == rawMessage, t.Kind() == reflect.Interface:
		return w.yaml()
	case t.Kind() == reflect.String:
		return text, nil
	case t.Kind() == reflect.Bool:
		if text != "true" && text != "false" {
			return nil, fmt.Errorf("%s is true or false, not %q", w.Path, text)
		}
		return text == "true", nil
	case t.Kind() == reflect.Int:
		if _, err := strconv.Atoi(text); err != nil {
			return nil, fmt.Errorf("%s is a whole number, not %q", w.Path, text)
		}
		return json.Number(text), nil
	case t.Kind() == reflect.Slice:
		return w.parseList(current, t.Elem(), flow)
	case flow:
		value, err := w.yaml()
		if _, ok := value.(Document); err == nil && !ok {
			return nil, fmt.Errorf("%s is an object, not a list", w.Path)
		}
		return value, err
	case t == reflect.TypeFor[manifest.Command]():
		return command(current, text), nil
	case t == reflect.TypeFor[manifest.Input]():
		if text == manifest.InputString {
			return Document{"type": text, "max_bytes": json.Number("8000")}, nil
		}
		return Document{"type": text}, nil
	case t == reflect.TypeFor[manifest.StepValue]():
		value, err := w.yaml()
		return Document{"value": value}, err
	default:
		return nil, fmt.Errorf("%s has fields: set them one by one, as in %s.NAME=VALUE, or give them all as {NAME: VALUE}", w.Path, w.Path)
	}
}

func (w *walk) yaml() (any, error) {
	value, err := readYAML(w.Value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", w.Path, err)
	}
	return value, nil
}

// parseList reads a list: YAML in brackets, the words of a command, or names
// with commas. The names of a list of objects put the ones there in that order.
func (w *walk) parseList(current any, t reflect.Type, flow bool) (any, error) {
	if flow {
		value, err := w.yaml()
		if err != nil {
			return nil, err
		}
		if _, ok := value.([]any); !ok {
			value = []any{value}
		}
		return value, nil
	}
	if t.Kind() == reflect.String {
		if name := w.Path[strings.LastIndex(w.Path, ".")+1:]; name == "argv" || name == "args" {
			return anyList(words(w.Value)), nil
		}
		return anyList(commaList(w.Value)), nil
	}
	out := []any{}
	items, _ := current.([]any)
	names := namesOf(items, t)
	for _, name := range commaList(w.Value) {
		if t == reflect.TypeFor[manifest.Alternate]() {
			adapter, model, hasModel := strings.Cut(name, ":")
			other := Document{"adapter": adapter}
			if hasModel {
				other["model"] = model
			}
			out = append(out, other)
			continue
		}
		i := slices.Index(names, name)
		if i < 0 {
			return nil, fmt.Errorf("%s has no %q to put in order: add it with %s+={...}", w.Path, name, w.Path)
		}
		out = append(out, items[i])
	}
	return out, nil
}

func anyList(items []string) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

// stringsOf returns the texts of a list of a document.
func stringsOf(value any) []string {
	items, _ := value.([]any)
	var out []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func commaList(text string) []string {
	var out []string
	for item := range strings.SplitSeq(text, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

var quoted = regexp.MustCompile(`"([^"]*)"|'([^']*)'|(\S+)`)

// words takes a command apart as a person types it, with quotes around what has spaces.
func words(text string) []string {
	var out []string
	for _, m := range quoted.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1]+m[2]+m[3])
	}
	return out
}

var (
	plainCommand  = regexp.MustCompile(`^[\w./:@%+,=-]+( +[\w./:@%+,=-]+)*$`)
	projectScript = regexp.MustCompile(`^[^/ ]+/`)
)

// command is a command that a project runs, from its text. One that needs a
// shell runs in sh, and so does a script of the project, which the daemon does
// not take as a program. What else the command already had stays.
func command(current any, text string) Document {
	argv := strings.Fields(text)
	if !plainCommand.MatchString(strings.TrimSpace(text)) || strings.Contains(argv[0], "=") || projectScript.MatchString(argv[0]) {
		argv = []string{"sh", "-c", strings.TrimSpace(text)}
	}
	out := Document{"timeout": "10m"}
	if before, ok := current.(Document); ok {
		maps.Copy(out, before)
	}
	out["argv"] = anyList(argv)
	return out
}

// fieldsOf maps the JSON names of the fields of a struct to their types.
func fieldsOf(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, t.NumField())
	for field := range t.Fields() {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && name != "-" {
			fields[name] = field.Type
		}
	}
	return fields
}

// keyOf is the field that names an item of a list of t, or "".
func keyOf(t reflect.Type) string {
	if t.Kind() != reflect.Struct {
		return ""
	}
	fields := fieldsOf(t)
	for _, name := range []string{"id", "name", "adapter"} {
		if _, ok := fields[name]; ok {
			return name
		}
	}
	return ""
}

func nameOf(item any, t reflect.Type) string {
	if text, ok := item.(string); ok {
		return text
	}
	object, _ := item.(Document)
	name, _ := object[keyOf(t)].(string)
	return name
}

func namesOf(items []any, t reflect.Type) []string {
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = nameOf(item, t)
	}
	return names
}

// CommandText shows a command of a project as a person types it.
func CommandText(value any) string {
	c, _ := value.(Document)
	argv := stringsOf(c["argv"])
	if len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c" {
		return argv[2]
	}
	return strings.Join(argv, " ")
}
