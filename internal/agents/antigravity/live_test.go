package antigravity

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
)

// TestLive runs one real agy turn through the sandbox. It never runs by
// default: set GOWORKER_AGY_LIVE=1 and describe the step with GOWORKER_AGY_*.
func TestLive(t *testing.T) {
	if os.Getenv("GOWORKER_AGY_LIVE") != "1" {
		t.Skip("set GOWORKER_AGY_LIVE=1 to run a real agy turn")
	}
	a, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	step := agents.Step{
		Workspace: os.Getenv("GOWORKER_AGY_WORKSPACE"),
		Prompt:    os.Getenv("GOWORKER_AGY_PROMPT"),
		Model:     "gemini-4-hydrogen-low",
		Access:    os.Getenv("GOWORKER_AGY_ACCESS"),
		Network:   os.Getenv("GOWORKER_AGY_NETWORK") == "1",
		LogPath:   os.Getenv("GOWORKER_AGY_LOG"),
		Timeout:   120 * time.Second,
	}
	res, err := a.Run(context.Background(), step, func(e agents.Event) { t.Logf("event %+v", e) })
	t.Logf("result %+v err %v", res, err)
}
