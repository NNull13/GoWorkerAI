package tasks

import "encoding/json"

// Action is the one thing that an approval lets happen: what, with which data,
// and on what. JSON tags define the canonical bytes of the approval subject;
// changing them changes the stored subject and its hash.
type Action struct {
	// Step is the step that acts, and Name the built-in action or the tool.
	Step string `json:"step"`
	Name string `json:"name"`
	// Kind is builtin, mail, webhook or code. About is what the tool is for.
	Kind  string `json:"kind"`
	About string `json:"about,omitempty"`
	// Data is exactly what the action receives. Fixed says that a person cannot
	// correct it here, because it names what the action changes.
	Data  json.RawMessage `json:"data"`
	Fixed bool            `json:"fixed,omitempty"`
	// Required names the fields of Data that need a value.
	Required []string `json:"required,omitempty"`
	// Target is the existing thing that it changes, if any.
	Target *ActionTarget `json:"target,omitempty"`
	// Why says why it asks: one of the Ask reasons. Detail adds the rule or the
	// failure in words.
	Why    string `json:"why"`
	Detail string `json:"detail,omitempty"`
	// Done are the actions of the task that already happened, and Next those
	// that follow.
	Done []ActionDone `json:"done,omitempty"`
	Next []ActionNext `json:"next,omitempty"`
}

// Reasons of Action.Why.
const (
	AskPolicy    = "policy"    // the step always asks
	AskRule      = "rule"      // a rule of the step asks
	AskRails     = "rails"     // the rails need a person
	AskAutonomy  = "autonomy"  // autonomy is paused
	AskProtected = "protected" // the target branch is protected
	AskChanged   = "changed"   // what was approved is not there any more
	AskFailed    = "failed"    // it failed and did nothing
	AskUncertain = "uncertain" // nobody knows whether it happened
)

// ActionTarget is what an action finds before it changes it.
type ActionTarget struct {
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	// DefaultBranch is what Branch is when the data of the action names none.
	DefaultBranch string `json:"default_branch,omitempty"`
	// Before and After are its state, such as draft and ready.
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	// Checks is the state of its checks: passed, failed, pending or empty.
	Checks string `json:"checks,omitempty"`
	// Protected is a branch that a person has to name to change it. Untested
	// says that nothing tests the result.
	Protected string `json:"protected,omitempty"`
	Untested  bool   `json:"untested,omitempty"`
}

// Same reports whether the target is still the one that a person saw. Its
// checks may have ended meanwhile, and older approvals have no default branch.
func (t *ActionTarget) Same(seen *ActionTarget) bool {
	if t == nil || seen == nil {
		return t == seen
	}
	now, before := *t, *seen
	now.Checks, before.Checks = "", ""
	now.DefaultBranch, before.DefaultBranch = "", ""
	return now == before
}

// BranchPush is the data of a BranchPushed event.
type BranchPush struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

// ActionDone is an action that happened, with what it gave back.
type ActionDone struct {
	Step   string          `json:"step"`
	Name   string          `json:"name"`
	Result json.RawMessage `json:"result,omitempty"`
}

// ActionNext is an action that follows, with the data that is known by now.
type ActionNext struct {
	Step string                     `json:"step"`
	Name string                     `json:"name"`
	Data map[string]json.RawMessage `json:"data,omitempty"`
	// From names where the rest of the data comes from.
	From map[string]string `json:"from,omitempty"`
	// Asks is when it asks: always, by_rule or never.
	Asks string `json:"asks"`
}

// Answers of a person to an action.
const (
	AnswerDo   = ""     // do it, or try it again
	AnswerSkip = "skip" // go on without it
	AnswerDone = "done" // it did happen
)

// MaxActionData bounds the data that a person corrects.
const MaxActionData = 48 << 10

// ActionAnswer is what a person decided about an action.
type ActionAnswer struct {
	// Answer is one of the Answer constants.
	Answer string `json:"answer,omitempty"`
	// Data replaces the one of the action, if set.
	Data json.RawMessage `json:"data,omitempty"`
	// ConfirmProtected repeats the name of a protected branch.
	ConfirmProtected string `json:"confirm_protected,omitempty"`
}
