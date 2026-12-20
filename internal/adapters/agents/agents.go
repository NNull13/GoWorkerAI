//go:build unix

// Package agents maps adapter names to runtime.Agent constructors. Adding an
// agent CLI means adding a folder under this directory and one Entry to the
// list below. The list is the only adapter list in the program.
package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/command"
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/config"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

// Adapter names.
const (
	Fake    = "fake"
	Command = "command"
	Codex   = "codex"
)

// Options carries the per-use settings an adapter may need at construction.
type Options struct {
	Executable string   // codex: absolute path; empty means codex from PATH
	Argv       []string // command: Argv[0] is an absolute path or a PATH name
}

// Constructor builds an agent from opts.
type Constructor func(opts Options) (runtime.Agent, error)

// Entry is the single description of one adapter.
type Entry struct {
	// Config tells manifest validation how profiles may use the adapter.
	Config config.Adapter
	// Manifest reports whether manifests may name the adapter. The command
	// adapter is internal: it runs project checks only.
	Manifest bool
	// New builds the agent.
	New Constructor
	// Version reports the adapter's CLI version for the executable, or is nil
	// when the adapter has no external CLI.
	Version func(ctx context.Context, executable string) (string, error)
}

var entries = []Entry{
	{
		Config:   config.Adapter{Name: Fake, DefaultShell: config.ShellNone},
		Manifest: true,
		New:      func(Options) (runtime.Agent, error) { return fake.New(fake.Config{}), nil },
	},
	{
		Config: config.Adapter{Name: Command},
		New: func(o Options) (runtime.Agent, error) {
			if o.Executable != "" {
				return nil, errors.New("command: uses only Argv; Executable must be empty")
			}
			return command.New(o.Argv)
		},
	},
	{
		Config: config.Adapter{
			Name:              Codex,
			DefaultShell:      config.ShellReadOnly,
			Shells:            []string{config.ShellReadOnly, config.ShellWorkspace},
			AcceptsExecutable: true,
		},
		Manifest: true,
		New: func(o Options) (runtime.Agent, error) {
			if len(o.Argv) > 0 {
				return nil, errors.New("codex: argv is fixed; Argv must be empty")
			}
			return codex.New(o.Executable)
		},
		Version: codex.Version,
	},
}

// Lookup returns the entry registered under name.
func Lookup(name string) (Entry, bool) {
	i := slices.IndexFunc(entries, func(e Entry) bool { return e.Config.Name == name })
	if i < 0 {
		return Entry{}, false
	}
	return entries[i], true
}

// Specs returns a copy of the adapters manifests may reference, in registry order.
func Specs() config.Adapters {
	var out config.Adapters
	for _, e := range entries {
		if e.Manifest {
			c := e.Config
			c.Shells = slices.Clone(c.Shells)
			out = append(out, c)
		}
	}
	return out
}

// Names returns the registered adapter names in sorted order.
func Names() []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Config.Name
	}
	slices.Sort(names)
	return names
}

// New builds the adapter registered under name.
func New(name string, opts Options) (runtime.Agent, error) {
	e, ok := Lookup(name)
	if !ok {
		return nil, fmt.Errorf("agents: unknown adapter %q", name)
	}
	return e.New(opts)
}
