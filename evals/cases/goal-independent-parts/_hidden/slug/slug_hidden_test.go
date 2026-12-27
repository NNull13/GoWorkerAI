package slug

import (
	"path/filepath"
	"testing"
)

func TestHiddenMake(t *testing.T) {
	for in, want := range map[string]string{
		"Hello, World!": "hello-world", "  a -- b  ": "a-b", "": "", "¡¿?!": "", "Año 2027: ÁÉÍÓÚÜ": "ano-2027-aeiouu", "日本 go": "go", "C++ & Go_1.27": "c-go-1-27",
	} {
		if got := Make(in); got != want {
			t.Errorf("Make(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHiddenHasTests(t *testing.T) {
	if files, err := filepath.Glob("*_test.go"); err != nil || len(files) < 2 {
		t.Error("the package has no tests of its own")
	}
}
