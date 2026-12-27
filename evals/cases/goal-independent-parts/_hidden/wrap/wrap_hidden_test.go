package wrap

import (
	"path/filepath"
	"testing"
)

func TestHiddenText(t *testing.T) {
	for _, tt := range []struct {
		name, in string
		width    int
		want     string
	}{
		{"nothing", " \n ", 5, ""},
		{"fits", "one two", 7, "one two"},
		{"breaks", "one two three", 7, "one two\nthree"},
		{"joins lines and spaces", "one\n two\t  three", 20, "one two three"},
		{"long word", "a incomprehensible b", 5, "a\nincomprehensible\nb"},
		{"characters, not bytes", "año ñandú", 9, "año ñandú"},
		{"paragraphs", "one two\n\n\n \nthree four", 5, "one\ntwo\n\nthree\nfour"},
	} {
		if got := Text(tt.in, tt.width); got != tt.want {
			t.Errorf("%s: Text(%q, %d) = %q, want %q", tt.name, tt.in, tt.width, got, tt.want)
		}
	}
}

func TestHiddenHasTests(t *testing.T) {
	if files, err := filepath.Glob("*_test.go"); err != nil || len(files) < 2 {
		t.Error("the package has no tests of its own")
	}
}
