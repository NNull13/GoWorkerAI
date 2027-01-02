package agents

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestModelCommandDeadline(t *testing.T) {
	t.Parallel()
	executable := filepath.Join(t.TempDir(), "provider")
	clitest.Write(t, executable, "exec sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if out, err := ModelCommand(ctx, executable, "codex", "", nil, "models"); !errors.Is(err, context.DeadlineExceeded) || out != nil {
		t.Fatalf("models deadline error = %v, want deadline exceeded", err)
	}
	if _, err := ModelCommand(t.Context(), executable+"-missing", "codex", "", nil); !errors.Is(err, ErrModelCLIAbsent) {
		t.Fatalf("missing provider error = %v, want %v", err, ErrModelCLIAbsent)
	}
}
