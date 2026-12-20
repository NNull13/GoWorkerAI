package agents

import (
	"context"
	"fmt"
	"slices"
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
	// DefaultShell is the native shell mode applied when a profile omits one.
	DefaultShell string
	// Shells lists the native shell modes the agent can honor. Empty accepts every mode.
	Shells []string
	// AcceptsExecutable reports whether a manifest may bind an executable path.
	AcceptsExecutable bool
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
			s.Shells = slices.Clone(s.Shells)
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
