package claude

import (
	"context"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
)

// Connection probes the default executable.
func Connection(ctx context.Context) agents.Connection { return ConnectionAt(ctx, "claude") }

// ConnectionAt probes the named executable.
func ConnectionAt(ctx context.Context, path string) agents.Connection {
	return agents.Probe(ctx, path, "claude")
}
