package hub

import "testing"

func TestSessionRef(t *testing.T) {
	for _, input := range []string{"", "legacy", ":id", "p:"} {
		if got := parseSessionRef(input); got != (sessionRef{}) {
			t.Errorf("parseSessionRef(%q) = %#v", input, got)
		}
	}
	for _, input := range []string{"p:id", "p:abc:def"} {
		if got := parseSessionRef(input).String(); got != input {
			t.Errorf("round trip %q = %q", input, got)
		}
	}
	if got := (sessionRef{profile: "p"}).String(); got != "" {
		t.Errorf("empty id encoded as %q", got)
	}
}
