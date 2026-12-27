package eval

import (
	"bytes"
	"strings"
	"testing"
)

func TestProgress(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	p := newProgress(&out, []Case{{Name: "overflow"}})
	p.add(Result{
		Case: "overflow", Repeat: 1, Outcome: OutcomeCorrect, CheckPass: true, Hidden: &HiddenCheck{}, Interventions: 1, Rounds: 2, FixAttempts: 3,
		TokensIn: new(int64(10)), TokensOut: new(int64(5)), CostMicroUSD: new(int64(250_000)), WallMS: 1_240,
	})
	p.add(Result{Case: "overflow", Repeat: 2, Outcome: OutcomeFailed, TokensIn: new(int64(10)), TokensOut: new(int64(5)), WallMS: 61_400})
	p.total()
	var got []string
	for line := range strings.Lines(out.String()) {
		got = append(got, strings.Join(strings.Fields(line), " "))
	}
	want := []string{
		"CASE RUN OUTCOME CHECK HIDDEN ASKED ROUNDS FIXES TOKENS IN TOKENS OUT COST USD TIME",
		"overflow 1 correct pass fail 1 2 3 10 5 0.2500 1.2s",
		"overflow 2 failed fail - 0 0 0 10 5 ? 1m1s",
		"TOTAL 2 1/2 correct 0/1 1 2 3 20 10 ? 1m3s",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("progress:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
