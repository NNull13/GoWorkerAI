package functions

import (
	"encoding/json"
	"strings"
	"testing"
)

func values(pairs ...string) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i]] = json.RawMessage(pairs[i+1])
	}
	return m
}

func expects(field, is, value string) map[string]Expect {
	return map[string]Expect{field: {Is: is, Value: json.RawMessage(value)}}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	good := Outcome{Output: values("n", "21", "d", "1210.50", "s", `"Paid: 5"`, "b", "true")}
	for _, tt := range []struct {
		name    string
		example Example
		got     Outcome
		wrong   string
	}{
		{"same number", Example{Output: expects("n", Exactly, "21.0")}, good, ""},
		{"same decimal", Example{Output: expects("d", Exactly, "1210.5")}, good, ""},
		{"another number", Example{Output: expects("n", Exactly, "22")}, good, "n"},
		{"a digit that a float would lose", Example{Output: expects("n", Exactly, "9007199254740993")}, Outcome{Output: values("n", "9007199254740992")}, "n"},
		{"part of a text", Example{Output: expects("s", Contains, `"Paid"`)}, good, ""},
		{"another text", Example{Output: expects("s", Exactly, `"Paid"`)}, good, "s"},
		{"any value", Example{Output: expects("b", Any, "")}, good, ""},
		{"a field that did not come", Example{Output: expects("x", Any, "")}, good, "x"},
		{"an error", Example{Output: expects("b", Any, "")}, Outcome{Error: "no"}, "no"},
		{"the error that it wants", Example{Fails: true, Error: "Not Found"}, Outcome{Error: "404: not found"}, ""},
		{"another error", Example{Fails: true, Error: "not found"}, Outcome{Error: "refused"}, "refused"},
		{"no error", Example{Fails: true}, good, "Paid"},
	} {
		wrong := tt.example.Compare(tt.got)
		if tt.wrong == "" && len(wrong) > 0 || tt.wrong != "" && (len(wrong) != 1 || !strings.Contains(wrong[0].Field+wrong[0].Got, tt.wrong)) {
			t.Errorf("%s: wrong = %+v", tt.name, wrong)
		}
	}
}

func TestExampleValidate(t *testing.T) {
	t.Parallel()
	d := Description{Inputs: []Field{{Name: "a", Type: Text}, {Name: "n", Type: Integer, Optional: true}}, Outputs: []Field{{Name: "s", Type: Text}, {Name: "b", Type: Boolean}}}
	for _, tt := range []struct {
		name    string
		example Example
		want    string
	}{
		{"complete", Example{Input: values("a", `"x"`, "n", "3"), Output: expects("s", Contains, `"x"`)}, ""},
		{"without the optional one", Example{Input: values("a", `"x"`)}, ""},
		{"without the input", Example{}, `"a" is missing`},
		{"another input", Example{Input: values("a", `"x"`, "z", "1")}, `no input "z"`},
		{"another type", Example{Input: values("a", "1")}, `"a" is not string`},
		{"a fraction", Example{Input: values("a", `"x"`, "n", "1.5")}, `"n" is not integer`},
		{"another output", Example{Input: values("a", `"x"`), Output: expects("z", Any, "")}, `no output "z"`},
		{"part of something that is not text", Example{Input: values("a", `"x"`), Output: expects("b", Contains, `"t"`)}, "not text"},
		{"another comparison", Example{Input: values("a", `"x"`), Output: expects("s", "like", `"t"`)}, "compared with"},
	} {
		err := tt.example.Validate(d)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}
