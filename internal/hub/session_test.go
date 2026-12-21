package hub

import "testing"

func TestSessionRef(t *testing.T) {
	for _, input := range []string{"", "legacy", ":id", "p:"} {
		if got := parseSessionRef(input); got != (sessionRef{}) {
			t.Errorf("parseSessionRef(%q) = %#v", input, got)
		}
	}
	for _, ref := range []sessionRef{{"p", "id"}, {"p", "abc:def"}, {"modern/vendor/model:version", "uuid"}} {
		if got := parseSessionRef(ref.String()); got != ref {
			t.Errorf("round trip %q = %+v, want %+v", ref.String(), got, ref)
		}
	}
	if got := (sessionRef{profile: "p"}).String(); got != "" {
		t.Errorf("empty id encoded as %q", got)
	}
}
