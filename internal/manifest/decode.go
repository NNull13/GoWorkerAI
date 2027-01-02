package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// maxDepth bounds document nesting. The deepest valid manifest path, a field of
// the output of a step inside two decisions, is about 16 levels deep.
const maxDepth = 32

type format int

const (
	formatJSON format = iota
	formatYAML
)

// decode turns a YAML or JSON document into a configDTO. Both formats are first
// reduced to the same generic tree (map[string]any, []any, string, bool,
// json.Number and nil), which is checked against the configDTO schema with
// exact field names before being decoded.
func decode(data []byte, f format) (configDTO, error) {
	if !utf8.Valid(data) {
		return configDTO{}, newErrors(CodeSyntax, "", "document is not valid UTF-8")
	}
	var (
		tree any
		perr *Error
	)
	if f == formatYAML {
		tree, perr = decodeYAML(data)
	} else {
		// Some Windows editors save JSON with a byte order mark; YAML skips it itself.
		tree, perr = decodeJSON(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), "")
	}
	if perr != nil {
		return configDTO{}, Errors{perr}
	}

	var errs Errors
	checkShape(tree, reflect.TypeFor[configDTO](), "", &errs)
	if len(errs) > 0 {
		return configDTO{}, errs
	}

	raw, err := json.Marshal(tree)
	if err != nil {
		return configDTO{}, newErrors(CodeSyntax, "", "re-encode document: %v", err)
	}
	var c configDTO
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&c); err != nil {
		return configDTO{}, newErrors(CodeInvalidType, "", "%v", err)
	}
	return c, nil
}

// decodeJSON parses exactly one JSON value, rejecting duplicate object keys.
// Numbers are kept as json.Number. Error paths are prefixed with root.
func decodeJSON(data []byte, root string) (any, *Error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, perr := jsonValue(dec, root, 0)
	if perr != nil {
		return nil, perr
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, jsonSyntaxError(root, err)
		}
		return nil, errorf(CodeSyntax, root, "unexpected data after the top-level value")
	}
	return v, nil
}

func jsonValue(dec *json.Decoder, path string, depth int) (any, *Error) {
	if depth > maxDepth {
		return nil, errorf(CodeTooLarge, path, "document is nested deeper than %d levels", maxDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, jsonSyntaxError(path, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := make(map[string]any)
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return nil, jsonSyntaxError(path, err)
			}
			key, _ := tok.(string) // the decoder only yields string keys
			keyPath := joinPath(path, key)
			if _, dup := obj[key]; dup {
				return nil, errorf(CodeDuplicateKey, keyPath, "key is defined more than once")
			}
			v, perr := jsonValue(dec, keyPath, depth+1)
			if perr != nil {
				return nil, perr
			}
			obj[key] = v
		}
		if _, err := dec.Token(); err != nil {
			return nil, jsonSyntaxError(path, err)
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			v, perr := jsonValue(dec, indexPath(path, len(arr)), depth+1)
			if perr != nil {
				return nil, perr
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, jsonSyntaxError(path, err)
		}
		return arr, nil
	}
	return nil, errorf(CodeSyntax, path, "unexpected %q", rune(delim))
}

func jsonSyntaxError(path string, err error) *Error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errorf(CodeSyntax, path, "unexpected end of document")
	}
	return errorf(CodeSyntax, path, "%v", err)
}

// decodeYAML parses a single YAML document into a generic tree.
func decodeYAML(data []byte) (any, *Error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errorf(CodeSyntax, "", "document is empty")
		}
		return nil, errorf(CodeSyntax, "", "%v%s", err, tabHint(data, err))
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case err == nil:
		return nil, errorf(CodeUnsupportedYAML, "", "multiple YAML documents are not allowed")
	case !errors.Is(err, io.EOF):
		return nil, errorf(CodeSyntax, "", "%v", err)
	}
	return yamlValue(&doc, "", 0)
}

// tabHint says that a tab indents a line when that is what YAML refused: its
// own error only talks about a character.
func tabHint(data []byte, err error) string {
	if !strings.Contains(err.Error(), "cannot start any token") {
		return ""
	}
	n := 0
	for line := range bytes.Lines(data) {
		n++
		indent := line[:len(line)-len(bytes.TrimLeft(line, " \t"))]
		if bytes.ContainsRune(indent, '\t') {
			return fmt.Sprintf("; line %d is indented with a tab, use spaces", n)
		}
	}
	return ""
}

func yamlValue(n *yaml.Node, path string, depth int) (any, *Error) {
	if depth > maxDepth {
		return nil, errorf(CodeTooLarge, path, "document is nested deeper than %d levels", maxDepth)
	}
	if n.Anchor != "" {
		return nil, errorf(CodeUnsupportedYAML, path, "anchors are not allowed (line %d)", n.Line)
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return nil, errorf(CodeUnsupportedYAML, path, "explicit tags are not allowed (line %d)", n.Line)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, errorf(CodeSyntax, path, "document is empty")
		}
		return yamlValue(n.Content[0], path, depth)
	case yaml.AliasNode:
		return nil, errorf(CodeUnsupportedYAML, path, "aliases are not allowed (line %d)", n.Line)
	case yaml.MappingNode:
		obj := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge" {
				return nil, errorf(CodeUnsupportedYAML, path, "merge keys are not allowed (line %d)", k.Line)
			}
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 {
				return nil, errorf(CodeUnsupportedYAML, path, "mapping keys must be plain strings (line %d)", k.Line)
			}
			keyPath := joinPath(path, k.Value)
			if _, dup := obj[k.Value]; dup {
				return nil, errorf(CodeDuplicateKey, keyPath, "key is defined more than once (line %d)", k.Line)
			}
			val, perr := yamlValue(v, keyPath, depth+1)
			if perr != nil {
				return nil, perr
			}
			obj[k.Value] = val
		}
		return obj, nil
	case yaml.SequenceNode:
		arr := make([]any, 0, len(n.Content))
		for i, item := range n.Content {
			val, perr := yamlValue(item, indexPath(path, i), depth+1)
			if perr != nil {
				return nil, perr
			}
			arr = append(arr, val)
		}
		return arr, nil
	case yaml.ScalarNode:
		return yamlScalar(n, path)
	}
	return nil, errorf(CodeUnsupportedYAML, path, "unsupported YAML node (line %d)", n.Line)
}

// yamlScalar converts the scalar types the schema can use. Floats,
// timestamps and binary data have no place in a manifest and are rejected
// rather than coerced.
func yamlScalar(n *yaml.Node, path string) (any, *Error) {
	switch tag := n.ShortTag(); tag {
	case "!!str":
		return n.Value, nil
	case "!!null":
		return nil, nil
	case "!!bool":
		var b bool
		if err := n.Decode(&b); err != nil {
			return nil, errorf(CodeInvalidType, path, "invalid boolean %q (line %d)", n.Value, n.Line)
		}
		return b, nil
	case "!!int":
		var i int64
		if err := n.Decode(&i); err != nil {
			return nil, errorf(CodeInvalidType, path, "integer %q does not fit in 64 bits (line %d)", n.Value, n.Line)
		}
		return json.Number(strconv.FormatInt(i, 10)), nil
	default:
		return nil, errorf(CodeUnsupportedYAML, path, "unsupported scalar type %s (line %d)", tag, n.Line)
	}
}

// checkShape verifies that a generic tree matches type t: objects only use
// the exact JSON names of struct fields, and every value has the expected
// kind. Null stands for the zero value and is accepted anywhere.
func checkShape(v any, t reflect.Type, path string, errs *Errors) {
	if v == nil || t == reflect.TypeFor[json.RawMessage]() {
		return
	}
	switch t.Kind() {
	case reflect.Interface:
		return
	case reflect.Pointer:
		checkShape(v, t.Elem(), path, errs)
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			errs.add(CodeInvalidType, path, "expected an object")
			return
		}
		fields := jsonFields(t)
		for _, key := range sortedKeys(obj) {
			keyPath := joinPath(path, key)
			ft, ok := fields[key]
			if !ok {
				errs.add(CodeUnknownField, keyPath, "unknown field %q", key)
				continue
			}
			checkShape(obj[key], ft, keyPath, errs)
		}
	case reflect.Map:
		obj, ok := v.(map[string]any)
		if !ok {
			errs.add(CodeInvalidType, path, "expected an object")
			return
		}
		for _, key := range sortedKeys(obj) {
			checkShape(obj[key], t.Elem(), joinPath(path, key), errs)
		}
	case reflect.Slice:
		arr, ok := v.([]any)
		if !ok {
			errs.add(CodeInvalidType, path, "expected a list")
			return
		}
		for i, item := range arr {
			checkShape(item, t.Elem(), indexPath(path, i), errs)
		}
	case reflect.String:
		if _, ok := v.(string); !ok {
			errs.add(CodeInvalidType, path, "expected a string")
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			errs.add(CodeInvalidType, path, "expected a boolean")
		}
	case reflect.Int:
		n, ok := v.(json.Number)
		if !ok {
			errs.add(CodeInvalidType, path, "expected an integer")
			return
		}
		if _, err := strconv.ParseInt(n.String(), 10, strconv.IntSize); err != nil {
			errs.add(CodeInvalidType, path, "expected an integer, got %s", n)
		}
	default:
		errs.add(CodeInvalidType, path, "unsupported field type %s", t)
	}
}

// DocumentType is the type of a configuration document. A program that changes
// one field reads there what the field takes.
func DocumentType() reflect.Type { return reflect.TypeFor[configDTO]() }

// jsonFields maps the JSON names of t's fields to their types.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, t.NumField())
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	return fields
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	return slices.Sorted(maps.Keys(m))
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func indexPath(base string, i int) string {
	return base + "[" + strconv.Itoa(i) + "]"
}
