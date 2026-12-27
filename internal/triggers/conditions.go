package triggers

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

const (
	// MatchAll and MatchAny say how many rules an item has to meet.
	MatchAll = rules.MatchAll
	MatchAny = rules.MatchAny

	// FilesField names the files that a commit changes. Only conditions can use it.
	FilesField = "files"
)

// Conditions decide, without an agent, whether an item starts a task. Without
// rules every item does.
type Conditions rules.Set

// Rule compares a field of an item with a text, ignoring case. A comparison
// may start with "not_".
type Rule = rules.Rule

// conditionFields lists what the rules of each source can read.
var conditionFields = map[string][]string{
	GitSource:    {"title", "message", "author", FilesField},
	GitHubSource: {"title", "body", "author"},
	MailSource:   {"subject", "body", "from"},

	PullRequestSource: {"title", "body", "author", "branch"},

	WorkflowSource: {"title", "result", "status"},
	WebhookSource:  {"text", "event"},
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
	case len(c.Rules) > rules.MaxRules:
		return fmt.Errorf("conditions have more than %d rules", rules.MaxRules)
	}
	for i, r := range c.Rules {
		if !slices.Contains(fields, r.Field) {
			return fmt.Errorf("condition %d: field must be one of %s", i+1, strings.Join(fields, ", "))
		}
		if err := r.Validate(); err != nil {
			return fmt.Errorf("condition %d: %w", i+1, err)
		}
	}
	return nil
}

// Met reports whether the fields of an item meet the conditions. An item
// without a field meets its "not_" rules.
func (c Conditions) Met(fields map[string]any) bool { return rules.Set(c).Met(fields) }

// Equal reports whether both hold the same rules.
func (c Conditions) Equal(other Conditions) bool { return rules.Set(c).Equal(rules.Set(other)) }

func (c Conditions) Reads(field string) bool { return rules.Set(c).Reads(field) }
