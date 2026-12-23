package rules

import (
	"strings"
	"testing"
)

func rule(field, is, value string) Rule { return Rule{Field: field, Is: is, Value: value} }

func TestRuleAnswer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		is    string
		want  string
		value any
		yes   Answer
	}{
		{"contains ignores case and spaces around", "contains", " login ", "Fix the Login", Yes},
		{"contains no", "contains", "release", "Fix the Login", No},
		{"equals the whole text", "equals", "ana", " Ana ", Yes},
		{"equals no part", "equals", "fix", "Fix the Login", No},
		{"starts with", "starts_with", "fix", "Fix the Login", Yes},
		{"ends with", "ends_with", "login", "Fix the Login", Yes},
		{"not", "not_contains", "release", "Fix the Login", Yes},
		{"one text of a list is enough", "starts_with", "docs/", []string{"a.go", "docs/API.md"}, Yes},
		{"not wants no text of a list", "not_starts_with", "docs/", []string{"a.go", "docs/API.md"}, No},
		{"an empty text is a value", "contains", "x", "", No},
		{"an empty text meets not", "not_contains", "x", "", Yes},
		{"an empty list is a value", "not_contains", "x", []string{}, Yes},
		{"a value of another type", "equals", "1", 1, Unknown},
		{"an unknown comparison", "like", "x", "x", Unknown},
	} {
		if got := rule("f", tt.is, tt.want).Answer(tt.value); got != tt.yes {
			t.Errorf("%s: answer = %d, want %d", tt.name, got, tt.yes)
		}
	}
}

func TestMissingValueNeverMatchesNot(t *testing.T) {
	t.Parallel()
	for comparison := range textTests {
		for _, is := range []string{comparison, negation + comparison} {
			set := Set{Rules: []Rule{rule("f", is, "x")}}
			if got := set.Answer(nil); got != Unknown {
				t.Errorf("%s without a value: answer = %d, want unknown", is, got)
			}
			// A filter keeps reading a missing value as an empty one.
			if got, want := set.Met(nil), is != comparison; got != want {
				t.Errorf("%s without a value: met = %t, want %t", is, got, want)
			}
		}
	}
}

func TestSetAnswer(t *testing.T) {
	t.Parallel()
	fields := map[string]any{"title": "Fix the Login"}
	yes, no, unknown := rule("title", "contains", "login"), rule("title", "contains", "release"), rule("amount", "equals", "5")
	for _, tt := range []struct {
		name  string
		match string
		rules []Rule
		want  Answer
	}{
		{"all by default", "", []Rule{yes, yes}, Yes},
		{"all with a no", MatchAll, []Rule{yes, no}, No},
		{"all with a missing value", MatchAll, []Rule{yes, unknown}, Unknown},
		{"a no settles all before a missing value", MatchAll, []Rule{no, unknown}, No},
		{"a no settles all after a missing value", MatchAll, []Rule{unknown, no}, No},
		{"any with a yes", MatchAny, []Rule{no, yes}, Yes},
		{"any without a yes", MatchAny, []Rule{no, no}, No},
		{"any with a missing value", MatchAny, []Rule{no, unknown}, Unknown},
		{"any keeps a missing value before a no", MatchAny, []Rule{unknown, no}, Unknown},
		{"a yes settles any after a missing value", MatchAny, []Rule{unknown, yes}, Yes},
	} {
		if got := (Set{Match: tt.match, Rules: tt.rules}).Answer(fields); got != tt.want {
			t.Errorf("%s: answer = %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestRuleValidate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		rule Rule
		want string
	}{
		{"good", rule("f", "not_ends_with", strings.Repeat("x", 512)), ""},
		{"comparison", rule("f", "like", "x"), "is must be"},
		{"blank value", rule("f", "equals", " "), "value must have"},
		{"long value", rule("f", "equals", strings.Repeat("x", 513)), "value must have"},
		{"two lines", rule("f", "equals", "a\nb"), "value must have"},
	} {
		err := tt.rule.Validate()
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}
