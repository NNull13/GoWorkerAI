package roman

import "testing"

func TestRoundTrip(t *testing.T) {
	text, err := Format(1994)
	if err != nil || text != "MCMXCIV" {
		t.Fatal(text, err)
	}
	if n, err := Parse(text); err != nil || n != 1994 {
		t.Fatal(n, err)
	}
}
