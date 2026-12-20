package daemon

import (
	"slices"

	"github.com/NNull13/GoWorkerAI/internal/config"
)

// Adapter names this build can run.
const (
	adapterFake  = "fake"
	adapterCodex = "codex"
)

// knownAdapters lists the adapters manifests may reference. The command
// adapter is excluded on purpose.
var knownAdapters = config.Adapters{
	{Name: adapterFake, DefaultShell: config.ShellNone},
	{
		Name:              adapterCodex,
		DefaultShell:      config.ShellReadOnly,
		Shells:            []string{config.ShellReadOnly, config.ShellWorkspace},
		AcceptsExecutable: true,
	},
}

// Adapters returns a copy of the adapters manifests may reference. The CLI
// validates manifests with it so it and the daemon always agree.
func Adapters() config.Adapters {
	out := slices.Clone(knownAdapters)
	for i := range out {
		out[i].Shells = slices.Clone(out[i].Shells)
	}
	return out
}
