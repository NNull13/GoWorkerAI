package claude

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

const claudeUsage = `{"num_turns":0,"total_cost_usd":0,"local_command":"usage","result":"You are currently using your subscription to power your Claude Code usage\n\nCurrent session: 9% used · 5m of 5h · resets Dec 26, 9:30pm (UTC)\nCurrent week (all models): 71% used · day 2 of 7 · resets Dec 31, 10pm (UTC)"}`

func TestParseClaudeLimits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	got, err := parseLimits([]byte(claudeUsage), now)
	if err != nil || len(got.Windows) != 2 {
		t.Fatalf("limits = %+v, %v", got, err)
	}
	want := []agents.LimitWindow{
		{Minutes: 300, UsedPercent: 9, ResetsAt: time.Date(2026, 12, 26, 21, 30, 0, 0, time.UTC)},
		{Minutes: 10080, UsedPercent: 71, ResetsAt: time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)},
	}
	for i, window := range got.Windows {
		if window != want[i] {
			t.Fatalf("window %d = %+v, want %+v", i, window, want[i])
		}
	}
	got, err = parseLimits([]byte(`{"num_turns":0,"local_command":"usage","result":"Other: 4% used\nCurrent week (Sonnet): 8.5% used"}`), now)
	if err != nil || len(got.Windows) != 1 || got.Windows[0] != (agents.LimitWindow{Group: "Sonnet", Minutes: 10080, UsedPercent: 8.5}) {
		t.Fatalf("limits = %+v, %v", got, err)
	}
}

// The cases run one by one: a script that another test's child still holds open
// for writing cannot start on Linux.
func TestClaudeLimitsSafety(t *testing.T) {
	for _, tt := range []struct {
		name, version, output string
		wantErr               error
		wantUsage             bool
	}{
		{name: "old", version: "2.1.99", wantErr: agents.ErrLimitsUnsupported},
		{name: "unknown", version: "unknown", wantErr: agents.ErrLimitsUnsupported},
		{name: "prerelease", version: "2.1.358-rc.1", wantErr: agents.ErrLimitsUnsupported},
		{name: "local", version: "2.1.358", output: claudeUsage, wantUsage: true},
		{name: "missing command", version: "2.1.1000", output: `{"num_turns":0,"result":"Current session: 9% used"}`, wantUsage: true, wantErr: agents.ErrUnsafeLimits},
		{name: "model turns", version: "2.2.0", output: `{"num_turns":1,"local_command":"usage"}`, wantUsage: true, wantErr: agents.ErrUnsafeLimits},
		{name: "unknown turns", version: "3.0.0", output: `{"num_turns":null,"local_command":"usage"}`, wantUsage: true, wantErr: agents.ErrUnsafeLimits},
	} {
		t.Run(tt.name, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "claude")
			clitest.Write(t, executable, `if [ "$*" = --version ]; then
	printf '%s\n' '`+tt.version+` (Claude Code)'
	exit 0
fi
touch "$0.usage"
[ "$*" = '--restricted --strict-mcp-config --no-session-persistence -p /usage --output-format json' ] || exit 2
printf '%s\n' '`+tt.output+`'`)
			_, err := Limits(t.Context(), executable)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
			_, statErr := os.Stat(executable + ".usage")
			if tt.wantUsage && statErr != nil || !tt.wantUsage && !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("usage command called: %v, want %v", statErr == nil, tt.wantUsage)
			}
		})
	}
}

func TestParseClaudeLimitsRejectsGarbage(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"garbage", "null", `{"local_command":"usage","num_turns":0,"result":"error"}`} {
		if _, err := parseLimits([]byte(input), time.Now()); err == nil || errors.Is(err, agents.ErrUnsafeLimits) {
			t.Errorf("%q: error = %v", input, err)
		}
	}
}
