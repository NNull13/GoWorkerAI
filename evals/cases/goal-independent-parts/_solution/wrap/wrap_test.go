package wrap

import "testing"

func TestText(t *testing.T) {
	if got := Text("a b c", 3); got != "a b\nc" {
		t.Fatalf("%q", got)
	}
}
