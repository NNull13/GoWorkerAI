// Package rules compares values with the rules that an operator writes. It
// decides without an agent, and knows nothing of where the values come from.
package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Kind is what a field holds, which says how a rule can compare it.
type Kind int

// Kinds of field.
const (
	// Text is free text, or a list of texts.
	Text Kind = iota
	// Choice is a text out of a few.
	Choice
	// Number is an exact number; see Decimal.
	Number
	// YesNo is true or false.
	YesNo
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
	equals        = "equals"
)

// textTests holds the comparisons of a text. Both texts come in lower case.
var textTests = map[string]func(text, value string) bool{
	"contains":    strings.Contains,
	equals:        func(text, value string) bool { return text == value },
	"starts_with": strings.HasPrefix,
	"ends_with":   strings.HasSuffix,
}

// numberTests holds the comparisons of a number. Each gets how the number
// compares with the value: below zero when it is less, above when it is more.
var numberTests = map[string]func(order int) bool{
	equals:         func(order int) bool { return order == 0 },
	"greater_than": func(order int) bool { return order > 0 },
	"less_than":    func(order int) bool { return order < 0 },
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

// Rule compares a field with a value. Texts ignore case, and their comparisons
// may start with "not_".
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

// ValidateFor checks the comparison and the value of the rule for a field of
// the given kind.
func (r Rule) ValidateFor(kind Kind) error {
	switch kind {
	case Number:
		if _, known := numberTests[r.Is]; !known {
			return errors.New("is must be equals, greater_than, or less_than")
		}
		if _, ok := Decimal(r.Value); !ok {
			return errors.New("value must be a number of at most 32 characters without an exponent, such as 1000.5")
		}
		return nil
	case YesNo:
		if r.Is != equals || r.Value != "true" && r.Value != "false" {
			return errors.New("is must be equals and value must be true or false")
		}
		return nil
	case Choice:
		if r.Is != equals {
			return errors.New("is must be equals")
		}
	}
	return r.Validate()
}

// Validate checks the comparison and the value of a rule that reads a text. The
// caller knows its fields.
func (r Rule) Validate() error {
	if _, known := textTests[strings.TrimPrefix(r.Is, negation)]; !known {
		return errors.New("is must be contains, equals, starts_with, or ends_with, with or without not_")
	}
	if strings.TrimSpace(r.Value) == "" || len(r.Value) > maxValueBytes || strings.ContainsFunc(r.Value, unicode.IsControl) {
		return fmt.Errorf("value must have 1 to %d bytes on one line", maxValueBytes)
	}
	return nil
}

// Answer compares a text, a json.Number, a bool, or each text of a list: one
// that fits is enough, and a "not_" rule wants none. An empty text or list is a
// value. Without a value, or with one that the comparison does not take, the
// answer is Unknown, also for a "not_" rule.
func (r Rule) Answer(value any) Answer {
	var texts []string
	switch value := value.(type) {
	case string:
		texts = []string{value}
	case []string:
		texts = value
	case json.Number:
		test, known := numberTests[r.Is]
		order, ok := compareDecimals(value.String(), r.Value)
		if !known || !ok {
			return Unknown
		}
		return answer(test(order))
	case bool:
		if r.ValidateFor(YesNo) != nil {
			return Unknown
		}
		return answer(strconv.FormatBool(value) == r.Value)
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
