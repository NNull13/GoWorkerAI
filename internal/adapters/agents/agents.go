//go:build unix

// Package agents maps adapter names to runtime.Agent constructors. Adding an
// agent CLI means adding a folder under this directory and one line to the
// registry below.
package agents

import (
	"errors"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/command"
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/fake"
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

var registry = map[string]Constructor{
	Fake: func(Options) (runtime.Agent, error) { return fake.New(fake.Config{}), nil },
	Command: func(o Options) (runtime.Agent, error) {
		if o.Executable != "" {
			return nil, errors.New("command: uses only Argv; Executable must be empty")
		}
		return command.New(o.Argv)
	},
	Codex: func(o Options) (runtime.Agent, error) {
		if len(o.Argv) > 0 {
			return nil, errors.New("codex: argv is fixed; Argv must be empty")
		}
		return codex.New(o.Executable)
	},
}

// Names returns the registered adapter names in sorted order.
func Names() []string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// New builds the adapter registered under name.
func New(name string, opts Options) (runtime.Agent, error) {
	build, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("agents: unknown adapter %q", name)
	}
	return build(opts)
}
