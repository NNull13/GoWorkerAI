package eval

import "testing"

func TestHiddenParseValuesAndErrors(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "42": 42, "-7": -7} {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "4x", " 4", "99999999999999999999"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) returned no error", in)
		}
	}
}
