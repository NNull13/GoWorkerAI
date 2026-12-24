package rules

import (
	"encoding/json"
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
		{"more than, by a cent", "greater_than", "1000", json.Number("1000.01"), Yes},
		{"not more than itself", "greater_than", "1000.00", json.Number("1000"), No},
		{"less than", "less_than", "-1", json.Number("-1.5"), Yes},
		{"numbers are equal, not their texts", "equals", "1000.50", json.Number("1000.5"), Yes},
		{"exact beyond a float", "greater_than", "9007199254740993", json.Number("9007199254740993.1"), Yes},
		{"a number with an exponent", "less_than", "5", json.Number("1e999999999"), Unknown},
		{"a number is no text", "contains", "1", json.Number("1"), Unknown},
		{"a text is no number", "greater_than", "1", "2", Unknown},
		{"yes", "equals", "true", true, Yes},
		{"no", "equals", "true", false, No},
		{"yes or no has no other value", "equals", "yes", true, Unknown},
		{"yes or no is only equal", "contains", "true", true, Unknown},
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
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := (Set{Match: tt.match, Rules: tt.rules}).Answer(fields); got != tt.want {
				t.Errorf("answer = %d, want %d", got, tt.want)
			}
		})
	}
}

// A trigger without conditions starts for every item, however its empty list is matched.
func TestSetWithoutRulesIsMet(t *testing.T) {
	t.Parallel()
	for _, match := range []string{"", MatchAll, MatchAny} {
		if !(Set{Match: match}).Met(map[string]any{"title": "Fix the Login"}) {
			t.Errorf("match %q without rules is not met", match)
		}
	}
}

func TestRuleValidate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		kind Kind
		rule Rule
		want string
	}{
		{"good", Text, rule("f", "not_ends_with", strings.Repeat("x", 512)), ""},
		{"comparison", Text, rule("f", "like", "x"), "is must be contains"},
		{"numbers are not for texts", Text, rule("f", "greater_than", "1"), "is must be contains"},
		{"blank value", Text, rule("f", "equals", " "), "value must have"},
		{"long value", Text, rule("f", "equals", strings.Repeat("x", 513)), "value must have"},
		{"two lines", Text, rule("f", "equals", "a\nb"), "value must have"},
		{"choice", Choice, rule("f", "equals", "invoice"), ""},
		{"part of a choice", Choice, rule("f", "contains", "invoice"), "is must be equals"},
		{"no choice", Choice, rule("f", "equals", ""), "value must have"},
		{"number", Number, rule("f", "less_than", "1000.50"), ""},
		{"text comparison of a number", Number, rule("f", "contains", "1"), "is must be equals, greater_than"},
		{"no number", Number, rule("f", "equals", "1,000"), "value must be a number"},
		{"yes", YesNo, rule("f", "equals", "true"), ""},
		{"yes in words", YesNo, rule("f", "equals", "yes"), "true or false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.rule.ValidateFor(tt.kind)
			if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Errorf("%v, want %q", err, tt.want)
			}
		})
	}
}
