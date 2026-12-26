package antigravity

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

const agyUsage = `{"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.9987,"reset_time":"2026-12-27T12:26:31Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.5},{"id":"gemini-other","window":"other","remaining_fraction":1}]}]}}}`

func TestAntigravityLimits(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "agy")
	clitest.Write(t, executable, `[ "$*" = 'usage --json' ] || exit 1
printf '%s\n' '`+agyUsage+`'`)
	got, err := Limits(t.Context(), executable)
	if err != nil || len(got.Windows) != 3 {
		t.Fatalf("limits = %+v, %v", got, err)
	}
	for i, want := range []struct {
		minutes int
		used    float64
		reset   time.Time
	}{
		{10080, 0.13, time.Date(2026, 12, 27, 12, 26, 31, 0, time.UTC)},
		{300, 50, time.Time{}},
		{0, 0, time.Time{}},
	} {
		w := got.Windows[i]
		if w.Group != "Gemini" || w.Minutes != want.minutes || math.Abs(w.UsedPercent-want.used) > 0.00001 || !w.ResetsAt.Equal(want.reset) {
			t.Errorf("window %d = %+v", i, w)
		}
	}
}

func TestParseAntigravityLimitsRejectsGarbage(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"garbage", `{"error":"private"}`, `{"command":{"data":{"groups":[{"buckets":[{"window":"5h"}]}]}}}`} {
		if _, err := parseLimits([]byte(input)); err == nil {
			t.Errorf("%q accepted", input)
		}
	}
}
