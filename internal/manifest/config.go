package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// APIVersion is the only manifest version this package understands.
const APIVersion = "goworker/v1"

// IsolationNone runs agents directly in the project workspace. It is the
// only isolation mode in the MVP and is acceptable for trusted manual use.
const IsolationNone = workflows.IsolationNone

// Access levels.
const (
	AccessReadOnly   = workflows.AccessReadOnly
	AccessEdit       = workflows.AccessEdit
	AccessEditAndRun = workflows.AccessEditAndRun
)

// Step types.
const (
	StepAgent    = "agent"
	StepCheck    = "check"
	StepApproval = "approval"
	StepDecision = "decision"
	StepTool     = "tool"
	StepAction   = "action"
	StepWorkflow = "workflow"
	StepParallel = "parallel"
)

// Input types.
const (
	InputString  = "string"
	InputInteger = "integer"
	InputBoolean = "boolean"
	InputDecimal = "decimal"
)

// Size limits. Byte limits count encoded UTF-8 bytes.
const (
	MaxManifestBytes     = 1 << 20  // manifest file read by Load
	MaxSnapshotBytes     = 16 << 20 // snapshot accepted by Parse
	MaxInstructionsBytes = 64 << 10 // inline or materialized instructions
	MaxPromptBytes       = 16 << 10 // per-step prompt
	MaxModelBytes        = 256
	MaxModels            = 4
	// MaxAlternates bounds Profile.Alternates.
	MaxAlternates = 3
	MaxEntries    = 128 // projects, profiles or workflows
	MaxArgs       = 256
	MaxArgBytes   = 4 << 10
	MaxSteps      = 64
	MaxInputs     = 64
	// MaxWorkflowDescriptionChars and MaxInputDescriptionChars bound the
	// descriptions in Unicode characters.
	MaxWorkflowDescriptionChars = 500
	MaxInputDescriptionChars    = 200
	MaxEnum                     = 256
	MaxInputBytes               = 64 << 10 // upper bound for Input.MaxBytes
	MaxHandoffBytes             = 64 << 10 // upper bound for Output.MaxBytes
)

// Duration bounds and defaults.
const (
	MinTimeout             = time.Second
	MaxRunTimeout          = 24 * time.Hour // profile and check timeouts
	MaxApprovalTimeout     = 30 * 24 * time.Hour
	DefaultProfileTimeout  = 30 * time.Minute
	DefaultCheckTimeout    = 10 * time.Minute
	DefaultApprovalTimeout = workflows.DefaultApprovalTimeout
)

// configDTO is an operator manifest. Projects, profiles and workflows are keyed
// by their IDs.
type configDTO struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion"`
	MaxSlots   *int   `json:"max_slots,omitempty" yaml:"max_slots,omitempty"`
	KeepAwake  *bool  `json:"keep_awake,omitempty" yaml:"keep_awake,omitempty"`

	// Language is the language of agent replies, en or es. When omitted,
	// replies follow the task request's language. Workflow authority ignores it.
	Language string `json:"language,omitempty" yaml:"language,omitempty"`

	// Executables optionally binds an adapter type to an absolute executable
	// path. Without a binding the adapter resolves its default executable.
	Executables map[string]string `json:"executables,omitempty" yaml:"executables,omitempty"`

	Skills    map[string]Skill      `json:"skills,omitempty" yaml:"skills,omitempty"`
	Tools     []Tool                `json:"tools,omitempty" yaml:"tools,omitempty"`
	Projects  map[string]Project    `json:"projects,omitempty" yaml:"projects,omitempty"`
	Profiles  map[string]Profile    `json:"profiles,omitempty" yaml:"profiles,omitempty"`
	Team      map[string]TeamMember `json:"team,omitempty" yaml:"team,omitempty"`
	Workflows map[string]Workflow   `json:"workflows,omitempty" yaml:"workflows,omitempty"`
	Triggers  map[string]triggerDTO `json:"triggers,omitempty" yaml:"triggers,omitempty"`
	Webhooks  *Webhooks             `json:"webhooks,omitempty" yaml:"webhooks,omitempty"`
	Rails     *Rails                `json:"rails,omitempty" yaml:"rails,omitempty"`

	// Retention bounds the automatic prune of run data. It grants nothing, so
	// it is not part of workflow authority.
	Retention *Retention `json:"retention,omitempty" yaml:"retention,omitempty"`

	// Approvals.Timeout is an alias of rails.approval.timeout. Normalization
	// moves it there.
	Approvals Approvals `json:"approvals,omitzero" yaml:"approvals,omitempty"`
}

// TeamMember describes a named member of the team roster mapped to a profile.
type TeamMember struct {
	Profile     string `json:"profile" yaml:"profile"`
	Role        string `json:"role" yaml:"role"`
	Description string `json:"description" yaml:"description"`
	MaxParallel *int   `json:"max_parallel,omitempty" yaml:"max_parallel,omitempty"`
}

// Skill stores either an operator path or materialized snapshot files.
type Skill struct {
	Path        string      `json:"path,omitempty" yaml:"path,omitempty"`
	Description string      `json:"description,omitempty" yaml:"description,omitempty"`
	Files       []SkillFile `json:"files,omitempty" yaml:"files,omitempty"`
}

// SkillFile is a base64 encoded file in a revision snapshot.
type SkillFile struct {
	Path string `json:"path" yaml:"path"`
	Data string `json:"data" yaml:"data"`
}

// Project is an authorized repository.
type Project struct {
	MaxParallel *int `json:"max_parallel,omitempty" yaml:"max_parallel,omitempty"`

	// Root is the absolute path of the project.
	Root string `json:"root" yaml:"root"`

	// BaseBranch is the local branch task workspaces start from. Empty means
	// the branch checked out in root when the task starts.
	BaseBranch string `json:"base_branch,omitempty" yaml:"base_branch,omitempty"`

	// Setup is the fixed command that prepares a new task workspace, such as one
	// that installs the dependencies that Git does not hold.
	Setup Command `json:"setup,omitzero" yaml:"setup,omitempty"`

	// Check is the fixed command run by check steps. It may be left empty if
	// no workflow runs a check step on this project.
	Check Command `json:"check,omitzero" yaml:"check,omitempty"`

	// Rails add to the top-level rails for workflows on this project.
	Rails *Rails `json:"rails,omitempty" yaml:"rails,omitempty"`
}

// Command is a fixed argv executed without a shell.
type Command struct {
	Argv    []string `json:"argv,omitempty" yaml:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Format  string   `json:"format,omitempty" yaml:"format,omitempty"`

	// MaxParallel limits how many tasks of the project run this check at once.
	// Omitted means 1. It is only valid on a project check.
	MaxParallel *int `json:"max_parallel,omitempty" yaml:"max_parallel,omitempty"`
	// Lint is an optional second command run after the main command passes.
	// Its failures are always in scope. It is only valid on a project check.
	Lint *Command `json:"lint,omitempty" yaml:"lint,omitempty"`
}

// Profile describes how an agent step runs.
type Profile struct {
	Adapter string   `json:"adapter" yaml:"adapter"`
	Tools   []string `json:"tools,omitempty" yaml:"tools,omitempty"`
	Skills  []string `json:"skills,omitempty" yaml:"skills,omitempty"`

	// Model is optional; the adapter default applies when empty.
	Model         *string  `json:"model,omitempty" yaml:"model,omitempty"`
	Models        []string `json:"models,omitempty" yaml:"models,omitempty"`
	ModelStrategy string   `json:"model_strategy,omitempty" yaml:"model_strategy,omitempty"`
	// Effort is one of workflows.Efforts; empty leaves it to the agent CLI.
	Effort string `json:"effort,omitempty" yaml:"effort,omitempty"`

	// Alternates are other adapters that can run the profile, in order of
	// preference after Adapter. AdapterStrategy says how the work is shared.
	Alternates      []Alternate `json:"alternates,omitempty" yaml:"alternates,omitempty"`
	AdapterStrategy string      `json:"adapter_strategy,omitempty" yaml:"adapter_strategy,omitempty"`

	// Instructions and InstructionsFile are mutually exclusive. Load replaces
	// InstructionsFile, relative to the manifest directory, by its content.
	Instructions     string `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	InstructionsFile string `json:"instructions_file,omitempty" yaml:"instructions_file,omitempty"`

	Timeout   string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Isolation string `json:"isolation,omitempty" yaml:"isolation,omitempty"`

	// MaxTurns limits agent turns; only adapters that can enforce it accept it.
	MaxTurns *int `json:"max_turns,omitempty" yaml:"max_turns,omitempty"`
	// MaxContinues limits additional invocations of an unfinished step.
	MaxContinues *int `json:"max_continues,omitempty" yaml:"max_continues,omitempty"`
	// MaxOutputBytes bounds the agent output of one step (default 4 MiB).
	MaxOutputBytes *int `json:"max_output_bytes,omitempty" yaml:"max_output_bytes,omitempty"`

	// Access is read_only, edit or edit_and_run. It defaults to read_only.
	Access string `json:"access,omitempty" yaml:"access,omitempty"`
	// Network lets the agent's own tools and commands reach the network.
	Network bool `json:"network,omitempty" yaml:"network,omitempty"`

	Native Native `json:"native,omitzero" yaml:"native,omitempty"`
}

// Alternate is another adapter that can run a profile.
type Alternate struct {
	Adapter string `json:"adapter" yaml:"adapter"`
	// Model is optional; the adapter default applies when empty.
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
}

// adapters lists every adapter that can run the profile.
func (p Profile) adapters() []string {
	names := []string{p.Adapter}
	for _, alternate := range p.Alternates {
		names = append(names, alternate.Adapter)
	}
	return names
}

// Native holds the controls enforced by the adapter's own CLI.
type Native struct {
	// Shell was replaced by access and network. It is decoded only so that
	// validation can name the replacement.
	Shell string `json:"shell,omitempty" yaml:"shell,omitempty"`

	// MCP lists native MCP servers. It is reserved and must be empty.
	MCP []string `json:"mcp,omitempty" yaml:"mcp,omitempty"`
}

// Workflow is an ordered list of steps that may run on the listed projects.
type Workflow struct {
	// Description tells a person or another program what the workflow is for.
	Description  string           `json:"description,omitempty" yaml:"description,omitempty"`
	FreshSession bool             `json:"fresh_session,omitempty" yaml:"fresh_session,omitempty"`
	Projects     []string         `json:"projects,omitempty" yaml:"projects,omitempty"`
	Inputs       map[string]Input `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	// StartsFrom names the input that says which branch or pull request a task starts with.
	StartsFrom string `json:"starts_from,omitempty" yaml:"starts_from,omitempty"`
	Steps      []Step `json:"steps,omitempty" yaml:"steps,omitempty"`

	// Rails add to the top-level and project rails for this workflow.
	Rails *Rails `json:"rails,omitempty" yaml:"rails,omitempty"`
}

// Input declares a primitive field of a task's input payload.
type Input struct {
	// Description says what to put in the input of a workflow.
	Description string `json:"description,omitempty" yaml:"description,omitempty"`

	Type     string `json:"type" yaml:"type"`
	Required bool   `json:"required,omitempty" yaml:"required,omitempty"`

	// MaxBytes is required for string inputs and forbidden otherwise.
	MaxBytes int `json:"max_bytes,omitempty" yaml:"max_bytes,omitempty"`

	// Enum optionally restricts string and integer inputs. Entries are
	// strings in both cases; integers use canonical decimal form ("42").
	Enum []string `json:"enum,omitempty" yaml:"enum,omitempty"`
}

// Step is one stage of a workflow.
//
// Agent steps need a Profile or Role and may set Prompt, From (earlier steps
// whose handoff they receive), and MaxFixAttempts. Check steps run the project check command.
// Approval steps need Of, the earlier steps whose evidence is reviewed. Parallel
// steps need Branches.
type Step struct {
	FreshSession *bool `json:"fresh_session,omitempty" yaml:"fresh_session,omitempty"`
	// AllowEmpty lets an editing agent step finish without changing the workspace.
	AllowEmpty *bool `json:"allow_empty,omitempty" yaml:"allow_empty,omitempty"`
	// Asks lets an agent step ask whoever requested the task for a value that is
	// missing.
	Asks          bool     `json:"asks,omitempty" yaml:"asks,omitempty"`
	ID            string   `json:"id" yaml:"id"`
	Type          string   `json:"type" yaml:"type"`
	Profile       string   `json:"profile,omitempty" yaml:"profile,omitempty"`
	Role          string   `json:"role,omitempty" yaml:"role,omitempty"`
	CrossProvider *bool    `json:"cross_provider,omitempty" yaml:"cross_provider,omitempty"`
	Check         *bool    `json:"check,omitempty" yaml:"check,omitempty"`
	Prompt        string   `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	From          []string `json:"from,omitempty" yaml:"from,omitempty"`
	Of            []string `json:"of,omitempty" yaml:"of,omitempty"`
	// Context guides repository exploration and prior evidence rendering.
	Context *StepContext `json:"context,omitempty" yaml:"context,omitempty"`
	// Output declares the typed handoff an agent step returns to later steps.
	Output *Output `json:"output,omitempty" yaml:"output,omitempty"`
	// MaxFixAttempts limits retries when the immediately following check fails.
	MaxFixAttempts *int `json:"max_fix_attempts,omitempty" yaml:"max_fix_attempts,omitempty"`
	// MaxRevisions limits the changes a reviewer can request at an approval step.
	MaxRevisions *int `json:"max_revisions,omitempty" yaml:"max_revisions,omitempty"`
	// Revise names the earlier agent step that runs again when a reviewer
	// asks for changes at an approval step. It defaults to the last agent step
	// before the approval.
	Revise string `json:"revise,omitempty" yaml:"revise,omitempty"`
	// Policy replaces the effective rails approval policy at an approval
	// step: always, by_risk or never.
	Policy string `json:"policy,omitempty" yaml:"policy,omitempty"`
	// Judge names the earlier agent step whose typed handoff verdict a
	// by_risk approval reads.
	Judge string `json:"judge,omitempty" yaml:"judge,omitempty"`
	// Wake makes an agent step a coordinator that parks between turns.
	Wake *StepWake `json:"wake,omitempty" yaml:"wake,omitempty"`
	// Rework sends an earlier agent step back for another round when this
	// agent step's handoff field holds a value.
	Rework *StepRework `json:"rework,omitempty" yaml:"rework,omitempty"`
	// Tool is the tool that a tool step uses once, and With what each of its
	// inputs receives. OnFailure is stop, the default, or continue.
	Tool      string               `json:"tool,omitempty" yaml:"tool,omitempty"`
	With      map[string]StepValue `json:"with,omitempty" yaml:"with,omitempty"`
	OnFailure string               `json:"on_failure,omitempty" yaml:"on_failure,omitempty"`
	// Action is the built-in action or the tool that an action step carries out.
	// Approval says when it asks a person: always, the default, by_rule, which
	// reads AskWhen, or never.
	Action   string           `json:"action,omitempty" yaml:"action,omitempty"`
	Approval string           `json:"approval,omitempty" yaml:"approval,omitempty"`
	AskWhen  *rules.Set       `json:"ask_when,omitempty" yaml:"ask_when,omitempty"`
	Branches []ParallelBranch `json:"branches,omitempty" yaml:"branches,omitempty"`
	Workflow string           `json:"workflow,omitempty" yaml:"workflow,omitempty"`
	Project  string           `json:"project,omitempty" yaml:"project,omitempty"`
	ForEach  string           `json:"for_each,omitempty" yaml:"for_each,omitempty"`
	Wait     *bool            `json:"wait,omitempty" yaml:"wait,omitempty"`
	// Paths are the ways out of a decision step, and Else the last one.
	Paths []StepPath `json:"paths,omitempty" yaml:"paths,omitempty"`
	Else  *StepElse  `json:"else,omitempty" yaml:"else,omitempty"`
	// Unknown says what a decision does when a missing value leaves the choice
	// open: wait for a person, the default, or take the path with that name.
	Unknown string `json:"unknown,omitempty" yaml:"unknown,omitempty"`
}

// StepValue is what an input of a tool receives: from names an input of the task
// (input.NAME), a field of an earlier step (STEP.FIELD), its whole answer (STEP),
// task.id or task.project; value is always the same.
type StepValue struct {
	From  string          `json:"from,omitempty" yaml:"from,omitempty"`
	Value json.RawMessage `json:"value,omitempty" yaml:"value,omitempty"`
}

// StepContext declares the source of a reading list and the evidence mode.
type StepContext struct {
	Touches      []string `json:"touches,omitempty" yaml:"touches,omitempty"`
	TouchesInput *string  `json:"touches_input,omitempty" yaml:"touches_input,omitempty"`
	Evidence     *string  `json:"evidence,omitempty" yaml:"evidence,omitempty"`
}

// Output declares the fields of a step's typed handoff.
type Output struct {
	Fields []OutputField `json:"fields,omitempty" yaml:"fields,omitempty"`

	// MaxBytes bounds the whole handoff. It defaults to 16384.
	MaxBytes int `json:"max_bytes,omitempty" yaml:"max_bytes,omitempty"`
}

// OutputField is a field of a handoff. It follows the rules of a workflow
// input.
type OutputField struct {
	MaxItems int           `json:"max_items,omitempty" yaml:"max_items,omitempty"`
	Fields   []OutputField `json:"fields,omitempty" yaml:"fields,omitempty"`
	Name     string        `json:"name" yaml:"name"`
	Type     string        `json:"type" yaml:"type"`
	Required bool          `json:"required,omitempty" yaml:"required,omitempty"`
	MaxBytes int           `json:"max_bytes,omitempty" yaml:"max_bytes,omitempty"`
	Enum     []string      `json:"enum,omitempty" yaml:"enum,omitempty"`
}

func (f OutputField) input() Input {
	return Input{Type: f.Type, Required: f.Required, MaxBytes: f.MaxBytes, Enum: f.Enum}
}

// Approvals holds global approval settings.
type Approvals struct {
	// Timeout expires pending approvals; expiry counts as a rejection. It is
	// an alias of rails.approval.timeout.
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

// Parse validates a stored JSON snapshot and returns its normalized workflow
// catalog. It reads only the snapshot bytes, which must already embed the
// instructions. It checks integrity but not the rules that constrain only new
// publications, so a revision accepted when it was published stays loadable.
func Parse(data []byte, adapters Adapters) (workflows.Catalog, error) {
	c, err := parse(data, adapters, false)
	if err != nil {
		return workflows.Catalog{}, err
	}
	return c.Catalog()
}

// ParseSnapshot returns the catalog and canonical bytes for publication. It
// enforces the publication rules that Parse leaves out.
func ParseSnapshot(data []byte, adapters Adapters) (workflows.Catalog, []byte, error) {
	c, err := parse(data, adapters, true)
	if err != nil {
		return workflows.Catalog{}, nil, err
	}
	cat, err := c.Catalog()
	if err != nil {
		return workflows.Catalog{}, nil, err
	}
	snapshot, err := marshalCanonical(c)
	return cat, snapshot, err
}

// Normalize returns the canonical bytes that a stored snapshot has today, which
// differ from the stored ones when a default was added since. Like Parse, it
// leaves out the publication rules.
func Normalize(data []byte, adapters Adapters) ([]byte, error) {
	c, err := parse(data, adapters, false)
	if err != nil {
		return nil, err
	}
	return marshalCanonical(c)
}

func parse(data []byte, adapters Adapters, publishing bool) (configDTO, error) {
	if len(data) > MaxSnapshotBytes {
		return configDTO{}, newErrors(CodeTooLarge, "", "snapshot exceeds %d bytes", MaxSnapshotBytes)
	}
	c, err := decode(data, formatJSON)
	if err != nil {
		return configDTO{}, err
	}
	c = c.normalized()
	if err := c.validateSnapshot(adapters, publishing); err != nil {
		return configDTO{}, err
	}
	return c, nil
}

// Canonical returns the canonical JSON snapshot of c, described in the
// package documentation. It fails if c is invalid or still references an
// instructions file. c itself is not modified.
func (c configDTO) Canonical(adapters Adapters) ([]byte, error) {
	n := c.normalized()
	if err := n.validateSnapshot(adapters, true); err != nil {
		return nil, err
	}
	return marshalCanonical(n)
}

// validateSnapshot validates a normalized config that must be
// self-contained. publishing adds the rules that constrain only new
// publications; stored snapshots are checked without them.
func (c configDTO) validateSnapshot(adapters Adapters, publishing bool) error {
	var errs Errors
	c.validate(&errs, adapters, publishing)
	for _, id := range sortedKeys(c.Skills) {
		if c.Skills[id].Path != "" {
			errs.add(CodeInvalidValue, joinPath("skills", id), "a snapshot must embed skill files")
		}
	}
	for _, id := range sortedKeys(c.Profiles) {
		if c.Profiles[id].InstructionsFile != "" {
			errs.add(CodeInvalidValue, joinPath(joinPath("profiles", id), "instructions_file"),
				"a snapshot must embed its instructions; load the manifest to materialize the file")
		}
	}
	return errs.err()
}

func marshalCanonical(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("config: encode canonical JSON: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// normalized returns a deep copy of c with defaults applied, durations and
// paths in canonical form and empty collections dropped. Values that cannot
// be normalized are kept as written so that validation reports them.
func (c configDTO) normalized() configDTO {
	n := configDTO{
		APIVersion: c.APIVersion,
		Tools:      append([]Tool(nil), c.Tools...),
		Language:   c.Language,
		Webhooks:   c.Webhooks.normalized(),
		Rails:      c.Rails.normalized(),
		Retention:  c.Retention.normalized(),
	}
	if c.KeepAwake != nil && !*c.KeepAwake {
		// Keeping awake is the default, so only an opt-out is recorded.
		n.KeepAwake = c.KeepAwake
	}
	if c.Approvals.Timeout != "" {
		timeout := normalizeDuration(c.Approvals.Timeout, 0)
		var invalid Errors
		checkDuration(&invalid, "", timeout, MaxApprovalTimeout)
		switch {
		case len(invalid) > 0:
			// Kept as written so that validation reports it at approvals.timeout.
			n.Approvals.Timeout = timeout
		case n.Rails == nil:
			n.Rails = &Rails{Approval: &RailsApproval{Timeout: timeout}}
		case n.Rails.Approval == nil:
			n.Rails.Approval = &RailsApproval{Timeout: timeout}
		case n.Rails.Approval.Timeout == "":
			n.Rails.Approval.Timeout = timeout
		default:
			// Both are set; validation reports the conflict.
			n.Approvals.Timeout = timeout
		}
	}
	if c.MaxSlots != nil {
		n.MaxSlots = new(*c.MaxSlots)
	}
	if len(c.Skills) > 0 {
		n.Skills = maps.Clone(c.Skills)
	}
	if len(c.Executables) > 0 {
		n.Executables = make(map[string]string, len(c.Executables))
		for name, path := range c.Executables {
			n.Executables[name] = cleanPath(path)
		}
	}
	if len(c.Projects) > 0 {
		n.Projects = make(map[string]Project, len(c.Projects))
		for id, p := range c.Projects {
			n.Projects[id] = p.normalized()
		}
	}
	if len(c.Profiles) > 0 {
		n.Profiles = make(map[string]Profile, len(c.Profiles))
		for id, p := range c.Profiles {
			n.Profiles[id] = p.normalized()
		}
	}
	if len(c.Team) > 0 {
		n.Team = maps.Clone(c.Team)
		for name, member := range n.Team {
			if member.MaxParallel != nil {
				member.MaxParallel = new(*member.MaxParallel)
				n.Team[name] = member
			}
		}
	}
	if len(c.Triggers) > 0 {
		n.Triggers = make(map[string]triggerDTO, len(c.Triggers))
		for id, t := range c.Triggers {
			n.Triggers[id] = t.normalized()
		}
	}
	if len(c.Workflows) > 0 {
		n.Workflows = make(map[string]Workflow, len(c.Workflows))
		for id, w := range c.Workflows {
			n.Workflows[id] = w.normalized()
		}
	}
	return n
}

func (p Project) normalized() Project {
	p.Root = cleanPath(p.Root)
	p.Setup = p.Setup.normalized()
	p.Check = p.Check.normalized()
	p.Rails = p.Rails.normalized()
	if p.MaxParallel != nil {
		p.MaxParallel = new(*p.MaxParallel)
	}
	return p
}

func (cmd Command) normalized() Command {
	n := Command{Argv: cloneStrings(cmd.Argv), Timeout: cmd.Timeout, Format: cmd.Format}
	if cmd.MaxParallel != nil {
		n.MaxParallel = new(*cmd.MaxParallel)
	}
	if len(n.Argv) > 0 {
		n.Timeout = normalizeDuration(cmd.Timeout, DefaultCheckTimeout)
	}
	if cmd.Lint != nil {
		lint := cmd.Lint.normalized()
		n.Lint = &lint
	}
	return n
}

func (p Profile) normalized() Profile {
	if p.Model != nil {
		if *p.Model == "" && p.Models == nil {
			p.Model = nil
		} else {
			p.Model = new(*p.Model)
		}
	}
	p.Models = slices.Clone(p.Models)
	if len(p.Models) >= 2 && p.ModelStrategy == workflows.ModelFallback {
		p.ModelStrategy = ""
	}
	p.Alternates = slices.Clone(p.Alternates)
	if len(p.Alternates) > 0 && p.AdapterStrategy == workflows.ModelFallback {
		p.AdapterStrategy = ""
	}
	if p.MaxContinues != nil && *p.MaxContinues == 0 {
		p.MaxContinues = nil
	}
	p.InstructionsFile = cleanPath(p.InstructionsFile)
	if p.Isolation == "" {
		p.Isolation = IsolationNone
	}
	if p.Access == "" {
		p.Access = AccessReadOnly
	}
	p.Tools = cloneStrings(p.Tools)
	p.Skills = cloneStrings(p.Skills)
	p.Native.MCP = cloneStrings(p.Native.MCP)
	p.Timeout = normalizeDuration(p.Timeout, DefaultProfileTimeout)
	return p
}

func (w Workflow) normalized() Workflow {
	n := Workflow{Description: w.Description, Projects: cloneStrings(w.Projects), FreshSession: w.FreshSession, StartsFrom: w.StartsFrom, Rails: w.Rails.normalized()}
	if len(w.Inputs) > 0 {
		n.Inputs = make(map[string]Input, len(w.Inputs))
		for name, in := range w.Inputs {
			in.Enum = cloneStrings(in.Enum)
			n.Inputs[name] = in
		}
	}
	n.Steps = normalizedSteps(w.Steps)
	return n
}

// normalizedSteps returns a deep copy of the steps in their normal form.
func normalizedSteps(steps []Step) []Step {
	if len(steps) == 0 {
		return nil
	}
	n := make([]Step, len(steps))
	for i, s := range steps {
		s.From = cloneStrings(s.From)
		s.Of = cloneStrings(s.Of)
		if s.Context != nil {
			ctx := *s.Context
			ctx.Touches = slices.Clone(ctx.Touches)
			if ctx.TouchesInput != nil {
				ctx.TouchesInput = new(*ctx.TouchesInput)
			}
			if ctx.Evidence != nil {
				ctx.Evidence = new(*ctx.Evidence)
			}
			s.Context = &ctx
		}
		if s.Output != nil {
			out := *s.Output
			out.Fields = cloneOutputFields(out.Fields)
			s.Output = &out
		}
		if s.FreshSession != nil {
			s.FreshSession = new(*s.FreshSession)
		}
		if s.AllowEmpty != nil {
			s.AllowEmpty = new(*s.AllowEmpty)
		}
		if s.Check != nil {
			s.Check = new(*s.Check)
		}
		if s.CrossProvider != nil {
			s.CrossProvider = new(*s.CrossProvider)
		}
		if s.MaxFixAttempts != nil {
			s.MaxFixAttempts = new(*s.MaxFixAttempts)
		}
		if s.MaxRevisions != nil {
			s.MaxRevisions = new(*s.MaxRevisions)
		}
		if s.Wake != nil {
			wake := s.Wake.normalized()
			s.Wake = &wake
		}
		if s.Rework != nil {
			rework := s.Rework.normalized()
			s.Rework = &rework
		}
		if s.Wait != nil {
			s.Wait = new(*s.Wait)
		}
		if s.Approval == workflows.AskAlways {
			s.Approval = ""
		}
		if s.AskWhen != nil {
			when := rules.Set{Match: s.AskWhen.Match, Rules: slices.Clone(s.AskWhen.Rules)}
			if when.Match == rules.MatchAll {
				when.Match = ""
			}
			s.AskWhen = &when
		}
		s.normalizeBranches()
		s.normalizePaths()
		n[i] = s
	}
	return n
}

func cloneOutputFields(fields []OutputField) []OutputField {
	out := slices.Clone(fields)
	for i := range out {
		out[i].Enum = cloneStrings(out[i].Enum)
		out[i].Fields = cloneOutputFields(out[i].Fields)
	}
	return out
}

func normalizeDuration(s string, def time.Duration) string {
	if s == "" {
		return def.String()
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return s
	}
	return d.String()
}

func cleanPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func cloneStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}
