package edit

import "testing"

func TestDefinition(t *testing.T) {
	t.Parallel()
	one := Document{"workflows": Document{"a": Document{"x": "1"}}}
	two := Document{"workflows": Document{"a": Document{"x": "1"}, "b": Document{"x": "2"}}}
	tests := []struct {
		name string
		d    Document
		pick string
		want string
	}{
		{"the definition itself", Document{"x": "0"}, "a", `{"x":"0"}`},
		{"by name", two, "b", `{"x":"2"}`},
		{"the only one", one, "c", `{"x":"1"}`},
		{"none of several", two, "c", ""},
	}
	for _, tt := range tests {
		got, err := Definition(tt.d, "workflows", tt.pick)
		if (err != nil) != (tt.want == "") || err == nil && asJSON(t, got) != tt.want {
			t.Errorf("%s: Definition = %v, %v; want %s", tt.name, got, err, tt.want)
		}
	}
}

func TestEntry(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if got, err := Entry(d, "team", "member", "ana"); err != nil || got["role"] != any("Writer") {
		t.Errorf("Entry = %v, %v", got, err)
	}
	if _, err := Entry(d, "skills", "skill", "x"); err == nil || err.Error() != "there is no skill x, and no other yet" {
		t.Errorf("error = %v", err)
	}
}
