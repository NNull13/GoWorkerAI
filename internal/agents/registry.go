package agents

import (
	"context"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Adapter names.
const (
	Fake    = "fake"
	Command = "command"
	Codex   = "codex"
)

// Spec describes how manifests may use an agent. It carries data only, so the
// package stays independent of manifest validation: the composition root
// converts specs to the form that validation expects.
type Spec struct {
	// Name is the value profiles use in their adapter field.
	Name string
	// Manifest reports whether manifests may name the agent. The command
	// agent is internal: it runs project checks only.
	Manifest bool
	// Policies lists the access and network pairs the agent can enforce.
	// Empty accepts every pair.
	Policies []workflows.Policy
	// AcceptsExecutable reports whether a manifest may bind an executable path.
	AcceptsExecutable bool
	// MaxTurns reports whether the adapter can enforce a turn limit.
	MaxTurns bool
	// StepContinuation reports support for resuming an unfinished step.
	StepContinuation bool
	// ValidModel optionally validates explicit model names in a model list.
	ValidModel func(string) bool
}

// Constructor builds an agent from opts.
type Constructor func(opts Options) (Agent, error)

// Entry is the single description of one agent.
type Entry struct {
	Spec Spec
	// New builds the agent.
	New Constructor
	// Version reports the agent CLI's version for the executable, or is nil
	// when the agent has no external CLI.
	Version func(ctx context.Context, executable string) (string, error)
}

// Registry maps agent names to their entries. The composition root builds it:
// the implementations import this package, so this package cannot list them.
type Registry struct {
	entries []Entry
}

// NewRegistry returns a registry of entries, kept in the given order.
func NewRegistry(entries ...Entry) *Registry {
	return &Registry{entries: slices.Clone(entries)}
}

// Lookup returns the entry registered under name.
func (r *Registry) Lookup(name string) (Entry, bool) {
	i := slices.IndexFunc(r.entries, func(e Entry) bool { return e.Spec.Name == name })
	if i < 0 {
		return Entry{}, false
	}
	return r.entries[i], true
}

// Specs returns a copy of the specs manifests may reference, in registry order.
func (r *Registry) Specs() []Spec {
	var out []Spec
	for _, e := range r.entries {
		if e.Spec.Manifest {
			s := e.Spec
			s.Policies = slices.Clone(s.Policies)
			out = append(out, s)
		}
	}
	return out
}

// Names returns the registered agent names in sorted order.
func (r *Registry) Names() []string {
	names := make([]string, len(r.entries))
	for i, e := range r.entries {
		names[i] = e.Spec.Name
	}
	slices.Sort(names)
	return names
}

// New builds the agent registered under name.
func (r *Registry) New(name string, opts Options) (Agent, error) {
	e, ok := r.Lookup(name)
	if !ok {
		return nil, fmt.Errorf("agents: unknown adapter %q", name)
	}
	return e.New(opts)
}
