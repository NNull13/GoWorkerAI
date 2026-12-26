package client

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var updateContract = flag.Bool("update-contract", false, "rewrite testdata/contract.golden from the package source")

// The exported types, fields with their JSON names, and constants of this
// package are the contract that Go programs and the daemon's JSON share. Any
// change to them shows up in testdata/contract.golden, so a review sees it
// before it becomes permanent. After an intended change, run:
//
//	go test ./client -run Contract -update-contract
func TestContractMatchesGolden(t *testing.T) {
	got := contractOf(t, ".")
	golden := filepath.Join("testdata", "contract.golden")
	if *updateContract {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the public contract changed; review the difference and rerun with -update-contract:\n%s", lineDiff(want, got))
	}
}

// contractOf lists, sorted, every exported type with its fields and JSON
// names, and every exported constant with its value, of the package in dir.
func contractOf(t *testing.T, dir string) []byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	c := contract{fset: token.NewFileSet()}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(c.fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				c.addDecl(gen)
			}
		}
	}
	slices.Sort(c.lines)
	return []byte(strings.Join(c.lines, "\n") + "\n")
}

// contract collects the lines of contractOf.
type contract struct {
	fset  *token.FileSet
	lines []string
}

func (c *contract) addDecl(gen *ast.GenDecl) {
	for _, spec := range gen.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if s.Name.IsExported() {
				c.addType(s)
			}
		case *ast.ValueSpec:
			if gen.Tok == token.CONST {
				c.addConsts(s)
			}
		}
	}
}

func (c *contract) addType(s *ast.TypeSpec) {
	st, ok := s.Type.(*ast.StructType)
	if !ok {
		c.lines = append(c.lines, fmt.Sprintf("type %s %s", s.Name, c.expr(s.Type)))
		return
	}
	c.lines = append(c.lines, "type "+s.Name.Name+" struct")
	for _, f := range st.Fields.List {
		tag := ""
		if f.Tag != nil {
			tag = reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("json")
		}
		if len(f.Names) == 0 {
			c.lines = append(c.lines, fmt.Sprintf("type %s.%s embedded json:%q", s.Name, c.expr(f.Type), tag))
			continue
		}
		for _, n := range f.Names {
			if n.IsExported() {
				c.lines = append(c.lines, fmt.Sprintf("type %s.%s %s json:%q", s.Name, n, c.expr(f.Type), tag))
			}
		}
	}
}

func (c *contract) addConsts(s *ast.ValueSpec) {
	for i, n := range s.Names {
		if !n.IsExported() {
			continue
		}
		value := "(implicit)"
		if i < len(s.Values) {
			value = c.expr(s.Values[i])
		}
		c.lines = append(c.lines, fmt.Sprintf("const %s = %s", n.Name, value))
	}
}

func (c *contract) expr(e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, c.fset, e) // Printing a parsed expression into a buffer cannot fail.
	return b.String()
}

// lineDiff lists the lines only in want (-) and only in got (+).
func lineDiff(want, got []byte) string {
	w, g := strings.Split(string(want), "\n"), strings.Split(string(got), "\n")
	var b strings.Builder
	for _, l := range w {
		if !slices.Contains(g, l) {
			b.WriteString("- " + l + "\n")
		}
	}
	for _, l := range g {
		if !slices.Contains(w, l) {
			b.WriteString("+ " + l + "\n")
		}
	}
	return b.String()
}
