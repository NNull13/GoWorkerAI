package triggers

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

const (
	// MatchAll and MatchAny say how many rules an item has to meet.
	MatchAll = "all"
	MatchAny = "any"

	maxRules     = 10
	maxRuleValue = 512

	// filesField names the files that a commit changes. Only conditions can use it.
	filesField = "files"
)

// ruleTests holds the comparisons of a rule. Both texts come in lower case.
var ruleTests = map[string]func(text, value string) bool{
	"contains":    strings.Contains,
	"equals":      func(text, value string) bool { return text == value },
	"starts_with": strings.HasPrefix,
	"ends_with":   strings.HasSuffix,
}

// Conditions decide, without an agent, whether an item starts a task. Without
// rules every item does.
type Conditions struct {
	Match string `json:"match,omitempty" yaml:"match,omitempty"`
	Rules []Rule `json:"rules,omitempty" yaml:"rules,omitempty"`
}

// Rule compares a field of an item with a text, ignoring case. A comparison
// may start with "not_".
type Rule struct {
	Field string `json:"field" yaml:"field"`
	Is    string `json:"is" yaml:"is"`
	Value string `json:"value" yaml:"value"`
}

// conditionFields lists what the rules of each source can read.
var conditionFields = map[string][]string{
	GitSource:    {"title", "message", "author", filesField},
	GitHubSource: {"title", "body", "author"},
	MailSource:   {"subject", "body", "from"},
}

// Validate checks the rules against the fields of a source.
func (c Conditions) Validate(source string) error {
	if len(c.Rules) == 0 {
		if c.Match != "" {
			return errors.New("conditions need at least one rule")
		}
		return nil
	}
	fields := conditionFields[source]
	switch {
	case len(fields) == 0:
		return fmt.Errorf("conditions are not supported for %s triggers", source)
	case c.Match != "" && c.Match != MatchAll && c.Match != MatchAny:
		return errors.New("conditions match must be all or any")
	case len(c.Rules) > maxRules:
		return fmt.Errorf("conditions have more than %d rules", maxRules)
	}
	for i, r := range c.Rules {
		_, known := ruleTests[strings.TrimPrefix(r.Is, "not_")]
		switch {
		case !slices.Contains(fields, r.Field):
			return fmt.Errorf("condition %d: field must be one of %s", i+1, strings.Join(fields, ", "))
		case !known:
			return fmt.Errorf("condition %d: is must be contains, equals, starts_with, or ends_with, with or without not_", i+1)
		case strings.TrimSpace(r.Value) == "" || len(r.Value) > maxRuleValue || strings.IndexFunc(r.Value, unicode.IsControl) >= 0:
			return fmt.Errorf("condition %d: value must have 1 to %d bytes on one line", i+1, maxRuleValue)
		}
	}
	return nil
}

// Met reports whether the fields of an item meet the conditions.
func (c Conditions) Met(fields map[string]any) bool {
	if len(c.Rules) == 0 {
		return true
	}
	meets := func(r Rule) bool { return r.met(fields[r.Field]) }
	if c.Match == MatchAny {
		return slices.ContainsFunc(c.Rules, meets)
	}
	return !slices.ContainsFunc(c.Rules, func(r Rule) bool { return !meets(r) })
}

// Equal reports whether both hold the same rules.
func (c Conditions) Equal(other Conditions) bool {
	return (c.Match == MatchAny) == (other.Match == MatchAny) && slices.Equal(c.Rules, other.Rules)
}

func (c Conditions) reads(field string) bool {
	return slices.ContainsFunc(c.Rules, func(r Rule) bool { return r.Field == field })
}

// met compares a text, or each text of a list: one that fits is enough, and a
// "not_" rule wants none.
func (r Rule) met(field any) bool {
	comparison, negated := strings.CutPrefix(r.Is, "not_")
	value, test := strings.ToLower(strings.TrimSpace(r.Value)), ruleTests[comparison]
	var texts []string
	switch field := field.(type) {
	case string:
		texts = []string{field}
	case []string:
		texts = field
	}
	return slices.ContainsFunc(texts, func(text string) bool {
		return test(strings.ToLower(strings.TrimSpace(text)), value)
	}) != negated
}
