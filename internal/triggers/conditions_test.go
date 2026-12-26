package triggers

import (
	"strings"
	"testing"
)

func TestConditionsMet(t *testing.T) {
	item := map[string]any{"title": "Fix the Login", "author": "Ana", "files": []string{"docs/API.md", "internal/hub/hub.go"}}
	rule := func(field, is, value string) Rule { return Rule{Field: field, Is: is, Value: value} }
	yes, no := rule("title", "contains", "login"), rule("title", "contains", "release")
	for _, tt := range []struct {
		name       string
		conditions Conditions
		want       bool
	}{
		{"no rules", Conditions{}, true},
		{"contains ignores case", Conditions{Rules: []Rule{yes}}, true},
		{"does not contain", Conditions{Rules: []Rule{no}}, false},
		{"not contains", Conditions{Rules: []Rule{rule("title", "not_contains", "release")}}, true},
		{"equals the whole text", Conditions{Rules: []Rule{rule("author", "equals", " ana ")}}, true},
		{"equals no part of it", Conditions{Rules: []Rule{rule("title", "equals", "fix")}}, false},
		{"not equals", Conditions{Rules: []Rule{rule("author", "not_equals", "ana")}}, false},
		{"starts with", Conditions{Rules: []Rule{rule("title", "starts_with", "fix")}}, true},
		{"does not start with", Conditions{Rules: []Rule{rule("title", "starts_with", "login")}}, false},
		{"ends with", Conditions{Rules: []Rule{rule("title", "ends_with", "login")}}, true},
		{"one file is enough", Conditions{Rules: []Rule{rule("files", "starts_with", "docs/")}}, true},
		{"not wants no file", Conditions{Rules: []Rule{rule("files", "not_starts_with", "docs/")}}, false},
		{"no file at all", Conditions{Rules: []Rule{rule("files", "ends_with", ".js")}}, false},
		{"all by default", Conditions{Rules: []Rule{yes, no}}, false},
		{"any", Conditions{Match: MatchAny, Rules: []Rule{no, yes}}, true},
		{"none of any", Conditions{Match: MatchAny, Rules: []Rule{no, no}}, false},
	} {
		if got := tt.conditions.Met(item); got != tt.want {
			t.Errorf("%s: met = %t, want %t", tt.name, got, tt.want)
		}
	}
}

func TestConditionsValidate(t *testing.T) {
	good := Rule{Field: "title", Is: "not_contains", Value: "wip"}
	for _, tt := range []struct {
		name, source, want string
		conditions         Conditions
	}{
		{"none on a schedule", ScheduleSource, "", Conditions{}},
		{"good", GitSource, "", Conditions{Match: MatchAny, Rules: []Rule{good}}},
		{"schedule", ScheduleSource, "not supported for schedule", Conditions{Rules: []Rule{good}}},
		{"no rules", GitSource, "at least one rule", Conditions{Match: MatchAll}},
		{"match", GitSource, "must be all or any", Conditions{Match: "some", Rules: []Rule{good}}},
		{"too many", GitSource, "more than 10", Conditions{Rules: make([]Rule, 11)}},
		{"files of an issue", GitHubSource, "field must be one of title, body, author", Conditions{Rules: []Rule{{Field: "files", Is: "contains", Value: "x"}}}},
		{"comparison", GitSource, "condition 2: is must be", Conditions{Rules: []Rule{good, {Field: "title", Is: "like", Value: "x"}}}},
		{"empty value", GitSource, "value must have", Conditions{Rules: []Rule{{Field: "title", Is: "contains", Value: " "}}}},
		{"long value", GitSource, "value must have", Conditions{Rules: []Rule{{Field: "title", Is: "contains", Value: strings.Repeat("x", 513)}}}},
	} {
		err := tt.conditions.Validate(tt.source)
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}
