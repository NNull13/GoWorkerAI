package antigravity

import (
	"context"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"testing"
)

func TestConnectionMissing(t *testing.T) {
	got := ConnectionAt(context.Background(), "/nonexistent/provider")
	if got.Installed || got.Version != nil || got.Auth != agents.AuthUnknown {
		t.Fatalf("unexpected connection: %+v", got)
	}
}
