// Package workflows defines the pure domain model of operator configuration:
// projects, profiles and workflows. It performs no I/O and knows nothing of
// the manifest format.
package workflows

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

// IsolationNone runs agents directly in the task workspace.
const IsolationNone = "none"

// Access levels a profile grants its agent inside the workspace. Each adapter
// maps them to its own CLI controls or rejects what it cannot enforce.
const (
	// AccessReadOnly reads workspace files; no writes, no commands.
	AccessReadOnly = "read_only"
	// AccessEdit reads and writes workspace files; no commands.
	AccessEdit = "edit"
	// AccessEditAndRun also runs commands, confined to the workspace as far
	// as the provider can enforce.
	AccessEditAndRun = "edit_and_run"
)

// Policy is one supported combination of access level and network setting.
type Policy struct {
	Access  string
	Network bool
}

// StepKind is the type of a workflow step.
type StepKind string

// Step kinds.
const (
	StepAgent    StepKind = "agent"
	StepCheck    StepKind = "check"
	StepApproval StepKind = "approval"
	StepDecision StepKind = "decision"
	StepTool     StepKind = "tool"
	StepAction   StepKind = "action"
	StepWorkflow StepKind = "workflow"
	StepParallel StepKind = "parallel"
)

// InputType is the primitive type of a task input field.
type InputType string

// Input types.
const (
	InputString  InputType = "string"
	InputList    InputType = "list"
	InputInteger InputType = "integer"
	InputBoolean InputType = "boolean"
	// InputDecimal is an exact number with an optional fraction, such as an
	// amount with cents.
	InputDecimal InputType = "decimal"
)

// Command is a fixed argv executed without a shell. A zero Command means
// "not configured".
type Command struct {
	Argv    []string
	Timeout time.Duration
	Format  string
	// MaxParallel is how many tasks of a project may run the check at once;
	// zero means one. Only the project check uses it.
	MaxParallel int
}

// CheckFormatGoTest enables Go test text diagnostics for a check command.
const CheckFormatGoTest = "go_test"

// Project is an authorized repository.
type Project struct {
	// MaxParallel is the project reservation limit.
	MaxParallel int
	ID          string
	// Root is the absolute path of the project.
	Root string
	// BaseBranch is the branch task workspaces start from; empty means the
	// one checked out in Root.
	BaseBranch string
	// Setup is the command that prepares a new workspace; zero if the project
	// needs none.
	Setup Command
	// Check is the command run by check steps; zero if the project has none.
	Check Command
	// Lint is the command run after Check passes; zero if the project has none.
	Lint Command
	// Rails are the project level of the rails; see EffectiveRails.
	Rails Rails
}

// Selection strategies for profiles with several models or adapters.
const (
	ModelFallback = "fallback"
	ModelRotate   = "rotate"
)

// Efforts lists the reasoning efforts a profile can ask of its model, from the
// least to the most.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// CanEdit reports whether an agent with the access may change its workspace.
func CanEdit(access string) bool { return access == AccessEdit || access == AccessEditAndRun }

// Profile describes how an agent step runs.
type Profile struct {
	ID string
	// Adapter names the agent adapter that runs the profile.
	Adapter string
	// Model is optional; the adapter default applies when empty.
	Model         string
	Models        []string
	ModelStrategy string
	// Effort is one of Efforts; empty leaves it to the agent CLI.
	Effort string
	// Alternates are the other ways to run the profile, after Adapter in order
	// of preference. A profile with alternates has at most one model of its own.
	Alternates []Choice
	// AdapterStrategy says how the work is shared among Adapter and Alternates.
	AdapterStrategy string
	Instructions    string
	Timeout         time.Duration
	Isolation       string
	// Access is the access level enforced by the adapter's own CLI.
	Access string
	// Network allows the agent's own tools and commands to reach the network.
	Network bool
	// Executable is the optional absolute path bound to the adapter.
	Executable string
	Tools      []string
	// MaxTurns limits agent turns when the adapter can enforce it; zero means no limit.
	MaxTurns int
	// MaxContinues bounds additional invocations of an unfinished step.
	MaxContinues int
	// MaxOutputBytes bounds the agent output of one step; zero means the hub default.
	MaxOutputBytes int
	Skills         []skills.Skill
}

// Choice is one adapter and model that can run a profile.
type Choice struct {
	Adapter string
	// Model is empty for the adapter default.
	Model string
	// Executable is the optional absolute path bound to the adapter.
	Executable string
}

// Choices lists what can run the profile, in order of preference. It is never
// empty.
func (p Profile) Choices() []Choice {
	if len(p.Alternates) == 0 && len(p.Models) > 1 {
		choices := make([]Choice, 0, len(p.Models))
		for _, model := range p.Models {
			choices = append(choices, Choice{p.Adapter, model, p.Executable})
		}
		return choices
	}
	return append([]Choice{{p.Adapter, p.Model, p.Executable}}, p.Alternates...)
}

// On returns the profile as the choice runs it.
func (p Profile) On(choice Choice) Profile {
	p.Adapter, p.Model, p.Executable = choice.Adapter, choice.Model, choice.Executable
	return p
}

// Input declares a primitive field of a task's input payload.
type Input struct {
	Name string
	// Description says what to put in the input of a workflow. It is empty for
	// the fields of a handoff, where the JSON of the authority leaves it out.
	Description string `json:",omitempty"`

	Type     InputType
	Required bool
	// MaxBytes bounds string inputs and is zero otherwise.
	MaxBytes int
	// Enum optionally restricts string and integer inputs; integers use
	// canonical decimal form.
	Enum []string
	// Lists are allowed in handoffs only and contain objects with scalar fields.
	MaxItems int
	Fields   []Input
}

// DefaultHandoffBytes applies to outputs that set no size limit.
const DefaultHandoffBytes = 16384

// Output declares the typed handoff an agent step returns to later steps.
type Output struct {
	Fields []Input
	// MaxBytes bounds the whole encoded handoff. Zero means
	// DefaultHandoffBytes.
	MaxBytes int
}

// Limit returns the byte limit of the handoff.
func (o Output) Limit() int {
	if o.MaxBytes == 0 {
		return DefaultHandoffBytes
	}
	return o.MaxBytes
}

// MaxStoredAnswer bounds an answer as its evidence stores it: a text inside a
// JSON object of at most 64 KiB, which also needs room for the other fields.
const MaxStoredAnswer = 64<<10 - 1024

// ValidateAnswer checks what a step hands over against the declared fields and
// returns it in canonical form. An answer inside the declared limit can still be
// too large to store, because each quote and line break takes more room there.
func (o Output) ValidateAnswer(root string, answer json.RawMessage) (json.RawMessage, error) {
	canonical, err := ValidateObject(root, o.Fields, answer, o.Limit())
	if err != nil {
		return nil, err
	}
	stored, err := json.Marshal(string(canonical))
	if err != nil {
		return nil, err
	}
	if len(stored) > MaxStoredAnswer {
		return nil, InputErrors{{root, fmt.Sprintf("takes %d bytes once stored, with its quotes and line breaks escaped, more than the limit of %d; make it shorter", len(stored), MaxStoredAnswer)}}
	}
	return canonical, nil
}

// Step is one stage of a workflow. Agent steps use Profile or Role, Prompt, From,
// Context, Output and MaxFixAttempts. Tool steps use Tool, With, GoOn and Output.
// Action steps also use Ask and AskWhen.
// Workflow steps use Send, With and Output. Parallel steps use Parallel, Send and
// Output. Approval steps use Of. Decision steps use Decision.
type Step struct {
	// In is the path of a decision that holds the step. It is zero for a step
	// that every task reaches.
	In Branch
	// Decision holds the paths of a decision step and is nil for any other.
	Decision *Decision
	// Tool is the tool that a tool step uses once, With what each of its inputs
	// receives, and GoOn lets the task follow when it fails.
	Tool string
	With map[string]Value
	GoOn bool
	// Ask says when an action step asks a person, and AskWhen holds the rules
	// of AskByRule.
	Ask     string
	AskWhen rules.Set
	// Send is how a workflow step or a parallel step sends tasks and waits for
	// them.
	Send *Send
	// Parallel holds the branches of a parallel step.
	Parallel []ParallelBranch
	// CompletionStatus enables the completion protocol for an agent step
	// whose profile permits continuation.
	CompletionStatus bool
	FreshSession     bool
	// AllowEmpty lets an editing step finish without changing the workspace.
	AllowEmpty bool
	// Asks lets an agent step stop and ask whoever requested the task for a value
	// that is missing. It grants nothing, so the authority leaves it out.
	Asks    bool
	ID      string
	Kind    StepKind
	Profile string
	Role    string
	// CrossProvider requires a member on a different adapter from the preceding editor.
	CrossProvider bool
	// Omitted leaves the step out of a task. It is only set by Catalog.TaskWorkflow.
	Omitted bool
	// Check indicates that the manifest inserted a check step immediately after this agent.
	Check  bool
	Prompt string
	// From lists earlier steps whose handoff an agent step receives.
	From []string
	// Context provides optional prompt guidance without granting authority.
	Context *StepContext
	// Output, if set, makes the step return a validated handoff that later
	// steps listing it in From receive as typed data.
	Output *Output
	// Unsure makes the prompt ask the agent to leave out an optional field of
	// Output when it is not sure of it, because a decision reads the answer.
	Unsure bool
	// Of lists earlier steps whose evidence an approval step reviews.
	Of []string
	// MaxFixAttempts limits retries after the next check fails. Zero disables retries.
	MaxFixAttempts int
	// MaxRevisions limits the revisions a reviewer can request at an approval
	// step. Zero means DefaultMaxRevisions.
	MaxRevisions int
	// Revise is the ID of the earlier agent step that runs again when a
	// reviewer asks for changes at an approval step. Empty means the last
	// agent step before the approval.
	Revise string
	// Policy, if set, replaces the effective rails approval policy at an
	// approval step; see GatePolicy.
	Policy string
	// Judge names the earlier agent step whose typed handoff carries the
	// verdict, needs_human and risk_reasons a by_risk approval reads.
	Judge string
	// Wake, if set, makes an agent step a coordinator that parks between turns.
	Wake *Wake
	// Rework, if set, sends an earlier agent step's work back for another
	// round when this agent step's handoff asks for changes.
	Rework *Rework
}

// StepContext configures an agent step's reading list and prior evidence.
type StepContext struct {
	Touches      []string
	TouchesInput string
	Evidence     string
}

// EvidenceReferences keeps evidence references and typed handoffs inline.
const EvidenceReferences = "references"

// DefaultMaxRevisions applies to approval steps that set no limit.
const DefaultMaxRevisions = 2

// RevisionLimit returns how many revisions an approval step allows.
func (s Step) RevisionLimit() int {
	if s.MaxRevisions == 0 {
		return DefaultMaxRevisions
	}
	return s.MaxRevisions
}

// Workflow is an ordered list of steps that may run on the listed projects.
type Workflow struct {
	FreshSession bool
	ID           string
	// Description tells a person or another program what the workflow is for. It
	// grants nothing, so the authority of the workflow leaves it out.
	Description string
	Projects    []string
	// Inputs are sorted by name.
	Inputs []Input
	// StartsFrom names the input that says which branch or pull request the
	// tasks start with, if any.
	StartsFrom string
	Steps      []Step
	// Rails are the workflow level of the rails; see EffectiveRails.
	Rails Rails
}

// WorkName returns the branch or pull request that a task with these inputs
// starts with, empty for none.
func (w Workflow) WorkName(inputs json.RawMessage) string {
	if w.StartsFrom == "" {
		return ""
	}
	var values map[string]any
	_ = json.Unmarshal(inputs, &values) // Admission validated them.
	name, _ := values[w.StartsFrom].(string)
	return strings.TrimSpace(name)
}

// ResultStep returns the step whose answer is the result of a task, of those that
// ran: the last one that makes the work, which is an agent step or one that waits
// for other tasks. An agent step that only judges the work, for a rework or an
// approval, counts when there is no other.
func (w Workflow) ResultStep(ran func(Step) bool) (Step, bool) {
	judges := make(map[string]bool)
	for _, step := range w.Steps {
		if step.Rework != nil {
			judges[step.ID] = true
		}
		if step.Judge != "" {
			judges[step.Judge] = true
		}
	}
	var judge *Step
	for i, step := range slices.Backward(w.Steps) {
		switch {
		case step.Kind != StepAgent && (step.Send == nil || !step.Send.Waits()) || !ran(step):
		case !judges[step.ID]:
			return step, true
		case judge == nil:
			judge = &w.Steps[i]
		}
	}
	if judge == nil {
		return Step{}, false
	}
	return *judge, true
}

// RevisedStep returns the position of the agent step that runs again when a
// reviewer asks for changes at the approval step at position gate: the step
// the gate names in Revise, else the last agent step before it, of those that a
// task that took the given paths runs. It reports false if there is none.
// Execution continues forward from the returned step, so the work never goes back
// over an action, which would happen twice.
func (w Workflow) RevisedStep(gate int, taken Taken) (int, bool) {
	revise := ""
	if gate >= 0 && gate < len(w.Steps) {
		revise = w.Steps[gate].Revise
	}
	for i := min(gate, len(w.Steps)) - 1; i >= 0; i-- {
		if w.Steps[i].Kind == StepAction && w.Route(i, taken) == RouteRuns {
			return 0, false
		}
		if w.Steps[i].Kind == StepAgent && (revise == "" || w.Steps[i].ID == revise) && w.Route(i, taken) == RouteRuns {
			return i, true
		}
	}
	return 0, false
}

// Catalog is the complete operator configuration in domain terms. Projects,
// Profiles and Workflows are keyed by ID.
type Catalog struct {
	// MaxSlots is the maximum number of dispatch slots.
	MaxSlots    int
	Tools       []Tool
	Executables map[string]string
	Projects    map[string]Project
	Profiles    map[string]Profile
	Workflows   map[string]Workflow
	Team        map[string]TeamMember
	Triggers    map[string]Trigger
	// Webhooks opens the port of the webhook triggers. It is no authority of a workflow.
	Webhooks Webhooks
	// Rails are the top level of the rails; see EffectiveRails. They are not
	// part of workflow authority.
	Rails Rails
	// Retention bounds the automatic prune of run data. It grants nothing, so
	// Authority ignores it.
	Retention Retention
	// Language is the language of agent replies, en or es. When empty, replies
	// follow the task request's language. Authority ignores this setting.
	Language string
	// KeepAwake lets the daemon hold a macOS power assertion during work. The
	// manifest default is true.
	KeepAwake bool
}

// Step returns the step with the given ID and its position.
func (w Workflow) Step(id string) (Step, int, bool) {
	for i, s := range w.Steps {
		if s.ID == id {
			return s, i, true
		}
	}
	return Step{}, -1, false
}

// AllowsProject reports whether the workflow may run on the project.
func (w Workflow) AllowsProject(id string) bool {
	return slices.Contains(w.Projects, id)
}

// Fresh reports whether the step must start a fresh provider conversation.
func (w Workflow) Fresh(step Step) bool { return w.FreshSession || step.FreshSession }

// Defaults of the automatic prune, used when the manifest sets no retention.
const (
	DefaultRetentionMaxAge         = 720 * time.Hour
	DefaultRetentionMaxBytes int64 = 5 << 30
	// DefaultBuildCacheMaxBytes is for the build cache of each project.
	DefaultBuildCacheMaxBytes int64 = 2 << 30
)

// Retention bounds the run data the hub prunes automatically. A zero limit is
// not applied, so zero for both turns automatic pruning off. It grants nothing,
// so Authority ignores it.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
	// BuildCacheMaxBytes bounds the build cache of each project.
	BuildCacheMaxBytes int64
}
