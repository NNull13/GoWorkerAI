package manifest

import "github.com/NNull13/GoWorkerAI/v2/internal/workflows"

// Test adapter names. The package itself knows none.
const (
	adapterFake  = "fake"
	adapterCodex = "codex"
)

var testAdapters = Adapters{
	{Name: adapterFake},
	{Name: "command", Policies: []workflows.Policy{{Access: AccessReadOnly}}},
	{Name: adapterCodex, AcceptsExecutable: true, Policies: []workflows.Policy{
		{Access: AccessReadOnly}, {Access: AccessEditAndRun}, {Access: AccessEditAndRun, Network: true},
	}},
}
