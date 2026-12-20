package main

import (
	"errors"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	gitworkspace "github.com/NNull13/GoWorkerAI/internal/workspaces/git"
)

// daemonDeps is the composition root: it picks the adapters the daemon runs on.
func daemonDeps(stateDir string) daemon.Deps {
	registry := newRegistry()
	return daemon.Deps{
		Dir: stateDir,
		OpenStore: func(path string) (daemon.Store, error) {
			store, err := sqlite.Open(path)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Workspace: gitworkspace.New(),
		NewAgent:  registry.New,
		Specs:     manifestAdapters(),
	}
}

// newRegistry lists every agent the program can run. It is the only agent
// list: adding an agent CLI means adding a package under internal/agents and
// one entry here.
func newRegistry() *agents.Registry {
	return agents.NewRegistry(
		agents.Entry{
			Spec: agents.Spec{Name: agents.Fake, Manifest: true, DefaultShell: workflows.ShellNone},
			New:  func(agents.Options) (agents.Agent, error) { return fake.New(fake.Config{}), nil },
		},
		agents.Entry{
			Spec: agents.Spec{Name: agents.Command},
			New: func(o agents.Options) (agents.Agent, error) {
				if o.Executable != "" {
					return nil, errors.New("command: uses only Argv; Executable must be empty")
				}
				return command.New(o.Argv)
			},
		},
		agents.Entry{
			Spec: agents.Spec{
				Name:              agents.Codex,
				Manifest:          true,
				DefaultShell:      workflows.ShellReadOnly,
				Shells:            []string{workflows.ShellReadOnly, workflows.ShellWorkspace},
				AcceptsExecutable: true,
			},
			New: func(o agents.Options) (agents.Agent, error) {
				if len(o.Argv) > 0 {
					return nil, errors.New("codex: argv is fixed; Argv must be empty")
				}
				return codex.New(o.Executable)
			},
			Version: codex.Version,
		},
		agents.Entry{
			Spec: agents.Spec{
				Name:              claude.Name,
				Manifest:          true,
				DefaultShell:      workflows.ShellReadOnly,
				Shells:            []string{workflows.ShellReadOnly},
				AcceptsExecutable: true,
			},
			New: func(o agents.Options) (agents.Agent, error) {
				if len(o.Argv) > 0 {
					return nil, errors.New("claude: argv is fixed; Argv must be empty")
				}
				return claude.New(o.Executable)
			},
			Version: claude.Version,
		},
	)
}

// manifestAdapters converts the agents manifests may name to the form that
// manifest validation expects.
func manifestAdapters() manifest.Adapters {
	var out manifest.Adapters
	for _, s := range newRegistry().Specs() {
		out = append(out, manifest.Adapter{
			Name:              s.Name,
			DefaultShell:      s.DefaultShell,
			Shells:            s.Shells,
			AcceptsExecutable: s.AcceptsExecutable,
		})
	}
	return out
}
