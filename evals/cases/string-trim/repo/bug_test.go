package eval

import "testing"

func TestClean(t *testing.T) {
	if Clean(" hi ") != "hi" {
		t.Fatal("expected trimmed string")
	}
}
