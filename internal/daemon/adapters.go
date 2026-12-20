package daemon

import "github.com/NNull13/GoWorkerAI/internal/config"

// Adapter names this build can run.
const (
	adapterFake  = "fake"
	adapterCodex = "codex"
)

// knownAdapters lists the adapters manifests may reference.
var knownAdapters = config.Adapters{
	{Name: adapterFake, DefaultShell: config.ShellNone},
	{Name: "command", DefaultShell: config.ShellNone, Shells: []string{config.ShellNone}},
	{
		Name:              adapterCodex,
		DefaultShell:      config.ShellReadOnly,
		Shells:            []string{config.ShellReadOnly, config.ShellWorkspace},
		AcceptsExecutable: true,
	},
}
