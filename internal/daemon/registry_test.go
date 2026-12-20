package daemon

import (
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
)

// testRegistry mirrors the agents cmd/goworker registers that daemon tests
// run: the fake agent and codex, which tests point at a stub executable.
func testRegistry() *agents.Registry {
	return agents.NewRegistry(
		agents.Entry{
			Spec: agents.Spec{Name: agents.Fake, Manifest: true, DefaultShell: manifest.ShellNone},
			New:  func(agents.Options) (agents.Agent, error) { return fake.New(fake.Config{}), nil },
		},
		agents.Entry{
			Spec: agents.Spec{Name: agents.Command},
			New:  func(o agents.Options) (agents.Agent, error) { return command.New(o.Argv) },
		},
		agents.Entry{
			Spec: agents.Spec{
				Name:              agents.Codex,
				Manifest:          true,
				DefaultShell:      manifest.ShellReadOnly,
				Shells:            []string{manifest.ShellReadOnly, manifest.ShellWorkspace},
				AcceptsExecutable: true,
			},
			New: func(o agents.Options) (agents.Agent, error) { return codex.New(o.Executable) },
		},
	)
}

func testAdapters() manifest.Adapters {
	var out manifest.Adapters
	for _, s := range testRegistry().Specs() {
		out = append(out, manifest.Adapter{
			Name:              s.Name,
			DefaultShell:      s.DefaultShell,
			Shells:            s.Shells,
			AcceptsExecutable: s.AcceptsExecutable,
		})
	}
	return out
}
