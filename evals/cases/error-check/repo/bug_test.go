package eval

import "testing"

func TestParse(t *testing.T) {
	if _, err := Parse("bad"); err == nil {
		t.Fatal("expected error")
	}
}
