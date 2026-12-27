package functions

import (
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// goTypes are the types that a field can have.
var goTypes = map[string]string{"string": Text, "int": Integer, "int64": Integer, "float64": Decimal, "bool": Boolean}

// goReaches are the packages with which a program leaves its process. The ones
// below them count too, except the ones that only read and write text.
var goReaches = []string{"net", "crypto/tls", "os/exec", "syscall", "plugin", "log/syslog", "unsafe"}

var goPlain = []string{"net/url", "net/mail", "net/netip", "net/textproto"}

// Format returns the code with the usual layout, or as it is when it cannot.
func Format(language, source string) string {
	if language != Go {
		return source
	}
	out, err := format.Source([]byte(source))
	if err != nil {
		return source
	}
	return string(out)
}

func describeGo(source string) (Description, []Problem) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tool.go", source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return Description{}, syntaxProblems(err)
	}
	r := goReader{fset: fset}
	if file.Name.Name != "tool" {
		r.problem(file.Name, PackageName, "the first line must be: package tool")
	}
	r.imports(file)
	var input, output, run bool
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				named, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				structure, ok := named.Type.(*ast.StructType)
				switch {
				case !ok:
				case named.Name.Name == "Input":
					input, r.d.Inputs = true, r.fields(structure)
				case named.Name.Name == "Output":
					output, r.d.Outputs = true, r.fields(structure)
				}
			}
		case *ast.FuncDecl:
			if decl.Recv == nil && decl.Name.Name == "Run" {
				run = isRun(decl.Type)
			}
		}
	}
	for _, need := range []struct {
		found         bool
		code, message string
	}{
		{input, NoInput, "the code needs a struct Input with what goes in"},
		{output, NoOutput, "the code needs a struct Output with what comes out"},
		{run, NoRun, "the code needs: func Run(in Input) (Output, error)"},
	} {
		if !need.found {
			r.problems = append(r.problems, Problem{Code: need.code, Message: need.message})
		}
	}
	ast.Inspect(file, r.look)
	r.d.Rehearsable = r.d.Network && !r.ownWay
	return r.d, r.problems
}

type goReader struct {
	fset     *token.FileSet
	d        Description
	problems []Problem
	// ownWay says that the code can reach the network without the usual client.
	ownWay bool
}

func (r *goReader) problem(node ast.Node, code, message string) {
	at := r.fset.Position(node.Pos())
	r.problems = append(r.problems, Problem{Line: at.Line, Column: at.Column, Code: code, Message: message})
}

func (r *goReader) imports(file *ast.File) {
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		first, _, _ := strings.Cut(path, "/")
		if path == "C" || strings.Contains(first, ".") {
			r.problem(spec, Library, "only the standard library of Go can be used, not "+path)
			continue
		}
		if slices.Contains(goPlain, path) || !slices.ContainsFunc(goReaches, func(p string) bool { return path == p || strings.HasPrefix(path, p+"/") }) {
			continue
		}
		r.d.Network = true
		r.ownWay = r.ownWay || path != "net/http"
	}
}

// fields reads the fields of a struct. The comment beside one says what it is.
func (r *goReader) fields(structure *ast.StructType) []Field {
	var fields []Field
	for _, f := range structure.Fields.List {
		kind, ok := f.Type.(*ast.Ident)
		if !ok || goTypes[kind.Name] == "" {
			r.problem(f, FieldType, "a field must be string, int, float64 or bool")
			continue
		}
		var tag string
		if f.Tag != nil {
			text, _ := strconv.Unquote(f.Tag.Value)
			tag = reflect.StructTag(text).Get("json")
		}
		given, options, _ := strings.Cut(tag, ",")
		comment := f.Comment.Text()
		if comment == "" {
			comment = f.Doc.Text()
		}
		for _, name := range f.Names {
			field := Field{Name: given, Type: goTypes[kind.Name], Description: strings.Join(strings.Fields(comment), " "), Optional: strings.Contains(options, "omitempty") || strings.Contains(options, "omitzero")}
			if field.Name == "" {
				field.Name = name.Name
			}
			if !unicode.IsUpper(rune(name.Name[0])) || !fieldName(field.Name) {
				r.problem(name, FieldName, "a field starts with a capital letter, and its json name has only letters, digits and _")
				continue
			}
			fields = append(fields, field)
		}
	}
	return fields
}

// look finds the keys that the code reads, and a client of its own.
func (r *goReader) look(node ast.Node) bool {
	switch node := node.(type) {
	case *ast.CallExpr:
		called, ok := node.Fun.(*ast.SelectorExpr)
		if !ok || len(node.Args) != 1 || called.Sel.Name != "Getenv" && called.Sel.Name != "LookupEnv" {
			return true
		}
		if text, ok := node.Args[0].(*ast.BasicLit); ok && text.Kind == token.STRING {
			name, _ := strconv.Unquote(text.Value)
			r.d.Keys = addKey(r.d.Keys, name)
		}
	case *ast.Ident:
		// Transport, DefaultTransport and RoundTripper replace the client.
		r.ownWay = r.ownWay || strings.Contains(node.Name, "Transport") || node.Name == "RoundTripper"
	}
	return true
}

func isRun(f *ast.FuncType) bool {
	is := func(list *ast.FieldList, want ...string) bool {
		if list == nil || len(list.List) != len(want) {
			return false
		}
		for i, field := range list.List {
			name, ok := field.Type.(*ast.Ident)
			if !ok || name.Name != want[i] || len(field.Names) > 1 {
				return false
			}
		}
		return true
	}
	return is(f.Params, "Input") && is(f.Results, "Output", "error")
}

func syntaxProblems(err error) []Problem {
	var list scanner.ErrorList
	if !errors.As(err, &list) {
		return []Problem{{Code: Syntax, Message: err.Error()}}
	}
	list.RemoveMultiples()
	problems := make([]Problem, len(list))
	for i, e := range list {
		problems[i] = Problem{Line: e.Pos.Line, Column: e.Pos.Column, Code: Syntax, Message: e.Msg}
	}
	return problems
}
