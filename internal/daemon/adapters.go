package daemon

import (
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents"
	"github.com/NNull13/GoWorkerAI/internal/config"
)

// Adapter names the daemon treats specially.
const (
	adapterFake  = agents.Fake
	adapterCodex = agents.Codex
)

// knownAdapters lists the adapters manifests may reference.
var knownAdapters = agents.Specs()

// Adapters returns a copy of the adapters manifests may reference. The CLI
// validates manifests with it so it and the daemon always agree.
func Adapters() config.Adapters { return agents.Specs() }
