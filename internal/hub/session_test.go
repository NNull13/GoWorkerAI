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

func TestRevisionSessionID(t *testing.T) {
	for _, tc := range []struct {
		name, checkpoint, profile, member, want string
	}{
		{"match", "dev:ada:sess-1", "dev", "ada", "sess-1"},
		{"provider id may contain colons", "dev:ada:a:b", "dev", "ada", "a:b"},
		{"profile mismatch", "dev:ada:sess-1", "other", "ada", ""},
		{"member mismatch", "dev:ada:sess-1", "dev", "bob", ""},
		{"profile step without member", "dev:dev:sess-1", "dev", "dev", "sess-1"},
		{"malformed without member", "dev:sess-1", "dev", "ada", ""},
		{"malformed without profile", "sess-1", "dev", "ada", ""},
		{"empty member segment", "dev::sess-1", "dev", "ada", ""},
		{"empty id segment", "dev:ada:", "dev", "ada", ""},
		{"empty ref", "", "dev", "ada", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := revisionSessionID(tc.checkpoint, tc.profile, tc.member); got != tc.want {
				t.Errorf("revisionSessionID(%q, %q, %q) = %q, want %q", tc.checkpoint, tc.profile, tc.member, got, tc.want)
			}
		})
	}
}
