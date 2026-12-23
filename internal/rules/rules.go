// Package rules compares values with the rules that an operator writes. It
// decides without an agent, and knows nothing of where the values come from.
package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

const (
	// MatchAll and MatchAny say how many rules of a set have to be met. A set
	// that says neither wants all of them.
	MatchAll = "all"
	MatchAny = "any"

	// MaxRules bounds the rules of a set.
	MaxRules = 10

	maxValueBytes = 512
	negation      = "not_"
)

// textTests holds the comparisons of a text. Both texts come in lower case.
var textTests = map[string]func(text, value string) bool{
	"contains":    strings.Contains,
	"equals":      func(text, value string) bool { return text == value },
	"starts_with": strings.HasPrefix,
	"ends_with":   strings.HasSuffix,
}

// Answer says whether a value meets a rule, or that nobody can tell.
type Answer int

// Answers of a rule. The zero value is Unknown, so an answer that was never
// worked out does not read as a no.
const (
	Unknown Answer = iota
	No
	Yes
)

func answer(met bool) Answer {
	if met {
		return Yes
	}
	return No
}

// Rule compares a field with a text, ignoring case. A comparison may start
// with "not_".
type Rule struct {
	Field string `json:"field" yaml:"field"`
	Is    string `json:"is" yaml:"is"`
	Value string `json:"value" yaml:"value"`
}

// Set is a list of rules and how many of them have to be met.
type Set struct {
	Match string `json:"match,omitempty" yaml:"match,omitempty"`
	Rules []Rule `json:"rules,omitempty" yaml:"rules,omitempty"`
}

// Validate checks the comparison and the value of the rule. The caller knows
// its fields.
func (r Rule) Validate() error {
	if _, known := textTests[strings.TrimPrefix(r.Is, negation)]; !known {
		return errors.New("is must be contains, equals, starts_with, or ends_with, with or without not_")
	}
	if strings.TrimSpace(r.Value) == "" || len(r.Value) > maxValueBytes || strings.ContainsFunc(r.Value, unicode.IsControl) {
		return fmt.Errorf("value must have 1 to %d bytes on one line", maxValueBytes)
	}
	return nil
}

// Answer compares a text, or each text of a list: one that fits is enough, and
// a "not_" rule wants none. An empty text or list is a value. Without a value
// the answer is Unknown, also for a "not_" rule.
func (r Rule) Answer(value any) Answer {
	var texts []string
	switch value := value.(type) {
	case string:
		texts = []string{value}
	case []string:
		texts = value
	default:
		return Unknown
	}
	comparison, negated := strings.CutPrefix(r.Is, negation)
	test, known := textTests[comparison]
	if !known {
		return Unknown
	}
	want := strings.ToLower(strings.TrimSpace(r.Value))
	return answer(slices.ContainsFunc(texts, func(text string) bool {
		return test(strings.ToLower(strings.TrimSpace(text)), want)
	}) != negated)
}

// Answer reads the rules without guessing: the answer is Unknown when a
// missing value could change it.
func (s Set) Answer(fields map[string]any) Answer {
	// One no settles a set that wants all, and one yes a set that wants any.
	settles, otherwise := No, Yes
	if s.Match == MatchAny {
		settles, otherwise = Yes, No
	}
	for _, r := range s.Rules {
		switch r.Answer(fields[r.Field]) {
		case settles:
			return settles
		case Unknown:
			otherwise = Unknown
		}
	}
	return otherwise
}

// Met reads the rules as a filter, where a missing value is an empty one: it
// meets every "not_" rule and no other. A set without rules is met.
func (s Set) Met(fields map[string]any) bool {
	meets := func(r Rule) bool {
		if met := r.Answer(fields[r.Field]); met != Unknown {
			return met == Yes
		}
		return strings.HasPrefix(r.Is, negation)
	}
	if s.Match == MatchAny && len(s.Rules) > 0 {
		return slices.ContainsFunc(s.Rules, meets)
	}
	return !slices.ContainsFunc(s.Rules, func(r Rule) bool { return !meets(r) })
}

// Equal reports whether both hold the same rules.
func (s Set) Equal(other Set) bool {
	return (s.Match == MatchAny) == (other.Match == MatchAny) && slices.Equal(s.Rules, other.Rules)
}

// Reads reports whether a rule reads the field.
func (s Set) Reads(field string) bool {
	return slices.ContainsFunc(s.Rules, func(r Rule) bool { return r.Field == field })
}
