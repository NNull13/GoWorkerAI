package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

// APIVersion is the only manifest version this package understands.
const APIVersion = "goworker/v1"

// Adapters that can run agent steps.
const (
	AdapterFake  = "fake"  // no-op runner used for tests and dry runs
	AdapterCodex = "codex" // Codex CLI
)

// IsolationNone runs agents directly in the project workspace. It is the
// only isolation mode in the MVP and is acceptable for trusted manual use.
const IsolationNone = "none"

// Native shell modes.
const (
	ShellNone      = "none"
	ShellReadOnly  = "read-only"
	ShellWorkspace = "workspace"
)

// Step types.
const (
	StepAgent    = "agent"
	StepCheck    = "check"
	StepApproval = "approval"
)

// Input types.
const (
	InputString  = "string"
	InputInteger = "integer"
	InputBoolean = "boolean"
)

// Size limits. Byte limits count encoded UTF-8 bytes.
const (
	MaxManifestBytes      = 1 << 20  // manifest file read by Load
	MaxSnapshotBytes      = 16 << 20 // snapshot accepted by Parse
	MaxInstructionsBytes  = 64 << 10 // inline or materialized instructions
	MaxPromptBytes        = 16 << 10 // per-step prompt
	MaxModelBytes         = 256
	MaxEntries            = 128 // projects, profiles or workflows
	MaxArgs               = 256
	MaxArgBytes           = 4 << 10
	MaxSteps              = 64
	MaxInputs             = 64
	MaxEnum               = 256
	MaxInputBytes         = 64 << 10 // upper bound for Input.MaxBytes
	MaxInputsPayloadBytes = 1 << 20  // whole payload given to ValidateInputs
)

// Duration bounds and defaults.
const (
	MinTimeout             = time.Second
	MaxRunTimeout          = 24 * time.Hour // profile and check timeouts
	MaxApprovalTimeout     = 30 * 24 * time.Hour
	DefaultProfileTimeout  = 30 * time.Minute
	DefaultCheckTimeout    = 10 * time.Minute
	DefaultApprovalTimeout = 24 * time.Hour
)

// Config is an operator manifest. Projects, profiles and workflows are keyed
// by their IDs.
type Config struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion"`

	// Executables optionally binds an adapter type to an absolute executable
	// path. Without a binding the adapter resolves its default executable.
	Executables map[string]string `json:"executables,omitempty" yaml:"executables,omitempty"`

	Projects  map[string]Project  `json:"projects,omitempty" yaml:"projects,omitempty"`
	Profiles  map[string]Profile  `json:"profiles,omitempty" yaml:"profiles,omitempty"`
	Workflows map[string]Workflow `json:"workflows,omitempty" yaml:"workflows,omitempty"`
	Approvals Approvals           `json:"approvals,omitzero" yaml:"approvals,omitempty"`
}

// Project is an authorized repository.
type Project struct {
	// Root is the absolute path of the project.
	Root string `json:"root" yaml:"root"`

	// Check is the fixed command run by check steps. It may be left empty if
	// no workflow runs a check step on this project.
	Check Command `json:"check,omitzero" yaml:"check,omitempty"`
}

// Command is a fixed argv executed without a shell.
type Command struct {
	Argv    []string `json:"argv,omitempty" yaml:"argv,omitempty"`
	Timeout string   `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

// Profile describes how an agent step runs.
type Profile struct {
	Adapter string `json:"adapter" yaml:"adapter"`

	// Model is optional; the adapter default applies when empty.
	Model string `json:"model,omitempty" yaml:"model,omitempty"`

	// Instructions and InstructionsFile are mutually exclusive. Load replaces
	// InstructionsFile, relative to the manifest directory, by its content.
	Instructions     string `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	InstructionsFile string `json:"instructions_file,omitempty" yaml:"instructions_file,omitempty"`

	Timeout   string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Isolation string `json:"isolation,omitempty" yaml:"isolation,omitempty"`
	Native    Native `json:"native,omitzero" yaml:"native,omitempty"`
}

// Native holds the controls enforced by the adapter's own CLI.
type Native struct {
	Shell string `json:"shell,omitempty" yaml:"shell,omitempty"`

	// MCP lists native MCP servers. It is reserved and must be empty.
	MCP []string `json:"mcp,omitempty" yaml:"mcp,omitempty"`
}

// Workflow is an ordered list of steps that may run on the listed projects.
type Workflow struct {
	Projects []string         `json:"projects,omitempty" yaml:"projects,omitempty"`
	Inputs   map[string]Input `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Steps    []Step           `json:"steps,omitempty" yaml:"steps,omitempty"`
}

// Input declares a primitive field of a task's input payload.
type Input struct {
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
// Agent steps need Profile and may set Prompt and From, the earlier steps
// whose handoff they receive. Check steps run the project check command.
// Approval steps need Of, the earlier steps whose evidence is reviewed.
type Step struct {
	ID      string   `json:"id" yaml:"id"`
	Type    string   `json:"type" yaml:"type"`
	Profile string   `json:"profile,omitempty" yaml:"profile,omitempty"`
	Prompt  string   `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	From    []string `json:"from,omitempty" yaml:"from,omitempty"`
	Of      []string `json:"of,omitempty" yaml:"of,omitempty"`
}

// Approvals holds global approval settings.
type Approvals struct {
	// Timeout expires pending approvals; expiry counts as a rejection.
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

// Parse decodes a JSON snapshot, typically produced by Canonical, and
// returns it normalized and validated. Unlike Load it never reads files, so
// every instructions_file must already be materialized.
func Parse(data []byte) (Config, error) {
	if len(data) > MaxSnapshotBytes {
		return Config{}, newErrors(CodeTooLarge, "", "snapshot exceeds %d bytes", MaxSnapshotBytes)
	}
	c, err := decode(data, formatJSON)
	if err != nil {
		return Config{}, err
	}
	c = c.normalized()
	if err := c.validateSnapshot(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Canonical returns the canonical JSON snapshot of c, described in the
// package documentation. It fails if c is invalid or still references an
// instructions file. c itself is not modified.
func (c Config) Canonical() ([]byte, error) {
	n := c.normalized()
	if err := n.validateSnapshot(); err != nil {
		return nil, err
	}
	return marshalCanonical(n)
}

// validateSnapshot validates a normalized config that must be
// self-contained.
func (c Config) validateSnapshot() error {
	var errs Errors
	c.validate(&errs)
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
func (c Config) normalized() Config {
	n := Config{
		APIVersion: c.APIVersion,
		Approvals:  Approvals{Timeout: normalizeDuration(c.Approvals.Timeout, DefaultApprovalTimeout)},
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
	if len(c.Workflows) > 0 {
		n.Workflows = make(map[string]Workflow, len(c.Workflows))
		for id, w := range c.Workflows {
			n.Workflows[id] = w.normalized()
		}
	}
	return n
}

func (p Project) normalized() Project {
	return Project{Root: cleanPath(p.Root), Check: p.Check.normalized()}
}

func (cmd Command) normalized() Command {
	n := Command{Argv: cloneStrings(cmd.Argv), Timeout: cmd.Timeout}
	if len(n.Argv) > 0 {
		n.Timeout = normalizeDuration(cmd.Timeout, DefaultCheckTimeout)
	}
	return n
}

func (p Profile) normalized() Profile {
	p.InstructionsFile = cleanPath(p.InstructionsFile)
	if p.Isolation == "" {
		p.Isolation = IsolationNone
	}
	if p.Native.Shell == "" {
		p.Native.Shell = defaultShell(p.Adapter)
	}
	p.Native.MCP = cloneStrings(p.Native.MCP)
	p.Timeout = normalizeDuration(p.Timeout, DefaultProfileTimeout)
	return p
}

func (w Workflow) normalized() Workflow {
	n := Workflow{Projects: cloneStrings(w.Projects)}
	if len(w.Inputs) > 0 {
		n.Inputs = make(map[string]Input, len(w.Inputs))
		for name, in := range w.Inputs {
			in.Enum = cloneStrings(in.Enum)
			n.Inputs[name] = in
		}
	}
	if len(w.Steps) > 0 {
		n.Steps = make([]Step, len(w.Steps))
		for i, s := range w.Steps {
			s.From = cloneStrings(s.From)
			s.Of = cloneStrings(s.Of)
			n.Steps[i] = s
		}
	}
	return n
}

// defaultShell returns the least permissive shell mode the adapter supports.
func defaultShell(adapter string) string {
	switch adapter {
	case AdapterCodex:
		return ShellReadOnly
	case AdapterFake:
		return ShellNone
	}
	return ""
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
