package workflows

import (
	"encoding/json"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

// Actions that GoWorkerAI brings. Any tool that a step can use is an action too.
const (
	// ActionMerge merges the work of the task into a branch of the project.
	ActionMerge = "merge"
	// ActionOpenPullRequest pushes the work of the task and opens a pull request.
	ActionOpenPullRequest = "open_pull_request"
	// ActionReadyPullRequest takes a pull request out of draft.
	ActionReadyPullRequest = "ready_pull_request"

	// KindBuiltin is the kind of the tools that stand for these actions.
	KindBuiltin = "builtin"
)

// When an action asks a person.
const (
	// AskAlways asks each time. It is the default.
	AskAlways = "always"
	// AskByRule asks when the rules of the step are met, or cannot be read.
	AskByRule = "by_rule"
	// AskNever acts without asking, unless the rails or a failure need a person.
	AskNever = "never"
)

var builtinActions = []Tool{
	{Name: ActionMerge, Kind: KindBuiltin,
		Inputs:  []functions.Field{{Name: "into", Type: functions.Text, Optional: true}, {Name: "method", Type: functions.Text, Optional: true}},
		Outputs: []functions.Field{{Name: "into", Type: functions.Text}, {Name: "commit", Type: functions.Text}}},
	{Name: ActionOpenPullRequest, Kind: KindBuiltin, Outside: true,
		Inputs: []functions.Field{{Name: "title", Type: functions.Text, Optional: true}, {Name: "body", Type: functions.Text, Optional: true},
			{Name: "into", Type: functions.Text, Optional: true}, {Name: "branch", Type: functions.Text, Optional: true}, {Name: "draft", Type: functions.Boolean, Optional: true}},
		Outputs: []functions.Field{{Name: "url", Type: functions.Text}, {Name: "number", Type: functions.Integer}, {Name: "branch", Type: functions.Text}, {Name: "commit", Type: functions.Text}}},
	{Name: ActionReadyPullRequest, Kind: KindBuiltin, Outside: true,
		Inputs:  []functions.Field{{Name: "pull_request", Type: functions.Text}},
		Outputs: []functions.Field{{Name: "url", Type: functions.Text}, {Name: "number", Type: functions.Integer}, {Name: "commit", Type: functions.Text}}},
}

// BuiltinAction returns an action that GoWorkerAI brings.
func BuiltinAction(name string) (Tool, bool) {
	i := slices.IndexFunc(builtinActions, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return Tool{}, false
	}
	return builtinActions[i], true
}

// ActionByName returns the tool that an action step uses, built in or of the
// catalog.
func (c Catalog) ActionByName(name string) (Tool, bool) {
	if t, ok := BuiltinAction(name); ok {
		return t, true
	}
	return c.ToolByName(name)
}

// TakesWork reports whether the action of the step takes the changed files of
// the task somewhere, so they have to be final and reviewed by then.
func (s Step) TakesWork() bool {
	return s.Kind == StepAction && (s.Tool == ActionMerge || s.Tool == ActionOpenPullRequest)
}

// Reviews reports whether a person always sees the changes of the task at the
// step, unless the policy of the approvals says otherwise.
func (s Step) Reviews() bool {
	return s.Kind == StepApproval || s.TakesWork() && s.Ask == AskAlways
}

// AskedByRule reads the rules that say whether an action step asks a person. It
// returns what they read, and asks too when a missing value leaves it open.
func (s Step) AskedByRule(inputs json.RawMessage, evidence map[string]StepEvidence) (Ruling, bool) {
	const asks = "ask"
	decision := Decision{Paths: []Path{{Name: asks, Rules: s.AskWhen}, {Name: ElsePath}}, Unknown: asks}
	ruling := decision.Rule(decision.Values(inputs, evidence, nil))
	return ruling, ruling.Path == asks
}

// askAuthority is the canonical form of when an action asks.
type askAuthority struct {
	Ask  string    `json:"ask"`
	When rules.Set `json:"when,omitzero"`
}

// CanonicalAsk returns what the authority of an action step says about when it asks.
func (s Step) CanonicalAsk() any { return askAuthority{s.Ask, s.AskWhen} }
