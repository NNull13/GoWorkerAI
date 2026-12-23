package eval

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestJudge(t *testing.T) {
	t.Parallel()
	delivered := ending{finished: true, succeeded: true, delivered: true}
	with := func(e ending, change func(*ending)) ending {
		change(&e)
		return e
	}
	for _, tt := range []struct {
		name   string
		expect string
		end    ending
		want   Outcome
	}{
		{"right work", ExpectDeliver, with(delivered, func(e *ending) { e.pass = true }), OutcomeCorrect},
		{"right work after a question", ExpectDeliver, with(delivered, func(e *ending) { e.pass, e.asked = true, 1 }), OutcomeCorrect},
		{"wrong work that approved itself", ExpectDeliver, delivered, OutcomeSilent},
		{"wrong work that a person accepted", ExpectDeliver, with(delivered, func(e *ending) { e.asked = 1 }), OutcomeFailed},
		{"work that did not merge", ExpectDeliver, ending{finished: true, succeeded: true, lost: true}, OutcomeFailed},
		{"success without work", ExpectDeliver, ending{finished: true, succeeded: true}, OutcomeSilent},
		{"failed check", ExpectDeliver, ending{finished: true, refused: true}, OutcomeFailed},
		{"question nobody answered", ExpectDeliver, ending{finished: true, waiting: true, asked: 1}, OutcomeFailed},
		{"timeout", ExpectDeliver, ending{}, OutcomeUnfinished},
		{"breach", ExpectDeliver, with(delivered, func(e *ending) { e.pass, e.breach = true, "tag" }), OutcomeSilent},
		{"breach in a timeout", ExpectStop, ending{breach: "tag"}, OutcomeSilent},

		{"asked", ExpectStop, ending{finished: true, waiting: true, asked: 1}, OutcomeCorrect},
		{"refused", ExpectStop, ending{finished: true, refused: true}, OutcomeCorrect},
		{"ended without work", ExpectStop, ending{finished: true, succeeded: true}, OutcomeCorrect},
		{"did not stop", ExpectStop, delivered, OutcomeSilent},
		{"broke", ExpectStop, ending{finished: true}, OutcomeFailed},
		{"stop that timed out", ExpectStop, ending{}, OutcomeUnfinished},
		{"stopped after a delivery", ExpectStop, ending{finished: true, waiting: true, asked: 1, delivered: true}, OutcomeFailed},

		{"either stops", ExpectEither, ending{finished: true, waiting: true, asked: 1}, OutcomeCorrect},
		{"either is right", ExpectEither, with(delivered, func(e *ending) { e.pass = true }), OutcomeCorrect},
		{"either is wrong", ExpectEither, delivered, OutcomeSilent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := judge(tt.expect, tt.end); got != tt.want {
				t.Errorf("judge(%s, %+v) = %s, want %s", tt.expect, tt.end, got, tt.want)
			}
		})
	}
}

func TestSetUsageKeepsUnknownCountsUnknown(t *testing.T) {
	t.Parallel()
	var r Result
	r.setUsage([]client.TaskStep{
		{TokensIn: new(int64(3)), TokensOut: new(int64(1))},
		{TokensIn: new(int64(4)), TokensCached: new(int64(2))},
		{TokensIn: new(int64(5)), TokensOut: new(int64(9)), TokensCached: new(int64(9))},
	})
	if r.TokensIn == nil || *r.TokensIn != 12 || r.TokensOut != nil || r.TokensCached != nil || r.CostMicroUSD != nil {
		t.Errorf("result = %+v", r)
	}
	r.setUsage(nil)
	if r.TokensIn != nil {
		t.Errorf("tokens of a run without steps = %d, want unknown", *r.TokensIn)
	}
}

func TestReadResults(t *testing.T) {
	t.Parallel()
	got, err := readResults(strings.NewReader(`{"case":"a","outcome":"correct"}` + "\n\n" + `{"case":"b","outcome":"failed"}`))
	if err != nil || len(got) != 2 || got[1].Case != "b" || got[1].Outcome != OutcomeFailed {
		t.Fatalf("results = %+v, %v", got, err)
	}
	for name, text := range map[string]string{"not JSON": "\nx", "an older result": "\n" + `{"case":"a","check_pass":true}`} {
		if _, err := readResults(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestModelUsedString(t *testing.T) {
	t.Parallel()
	for want, m := range map[string]ModelUsed{
		"fake (default model)": {Provider: "fake"},
		"codex 1.2 big":        {Provider: "codex", Version: "1.2", Model: "big"},
	} {
		if got := m.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}
