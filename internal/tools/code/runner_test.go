package code

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type fakeWorkshop struct {
	tools.Workshop
	outcome functions.Outcome
	calls   int
}

func (w *fakeWorkshop) Try(context.Context, functions.Function, json.RawMessage, time.Duration) (functions.Outcome, error) {
	w.calls++
	return w.outcome, nil
}

func TestRunnerGivesTheAgentWhatTheCodeSays(t *testing.T) {
	t.Parallel()
	w := &fakeWorkshop{outcome: functions.Outcome{Output: map[string]json.RawMessage{"id": json.RawMessage(`"m1"`)}, Log: "private"}}
	r := &Runner{Workshop: w}
	def := workflows.Tool{Name: "send", Kind: "code", Language: functions.Go}
	if out, _, err := r.Run(t.Context(), "t1", def, "", nil); err != nil || string(out) != `{"id":"m1"}` {
		t.Errorf("output = %s, %v", out, err)
	}
	w.outcome = functions.Outcome{Error: "the number is wrong", Log: "private"}
	if _, _, err := r.Run(t.Context(), "t1", def, "", nil); err == nil || err.Error() != "the number is wrong" {
		t.Errorf("error = %v", err)
	}
}

func TestRunnerLimitsWhatActsOutside(t *testing.T) {
	t.Parallel()
	w := &fakeWorkshop{}
	r := &Runner{Workshop: w}
	for _, outside := range []bool{false, true} {
		w.calls = 0
		def := workflows.Tool{Name: "send", Kind: "code", Outside: outside}
		var err error
		for range maxOutside + 1 {
			_, _, err = r.Run(t.Context(), "t1", def, "", nil)
		}
		if limited := err != nil && strings.Contains(err.Error(), "limit"); limited != outside || outside && w.calls != maxOutside {
			t.Errorf("outside %t: %d calls, %v", outside, w.calls, err)
		}
	}
}

func TestRunnerSaysWhenTheCodeMayHaveActed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name                     string
		outside, uncertain, want bool
	}{
		{"cut outside", true, true, true},
		{"refused outside", true, false, false},
		{"cut without acting", false, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &Runner{Workshop: &fakeWorkshop{outcome: functions.Outcome{Error: "EOF", Uncertain: tt.uncertain}}}
			_, _, err := r.Run(t.Context(), "t1", workflows.Tool{Name: "send", Kind: "code", Outside: tt.outside}, "", nil)
			if err == nil || errors.Is(err, tools.ErrUncertain) != tt.want {
				t.Errorf("error = %v, want uncertain %t", err, tt.want)
			}
		})
	}
}
