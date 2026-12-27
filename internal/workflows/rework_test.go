package workflows

import "testing"

func TestReworkMatches(t *testing.T) {
	rework := Rework{Step: "implement", Field: "verdict", Equals: "changes", MaxRounds: 2}
	for _, tt := range []struct {
		name, handoff string
		want          bool
	}{
		{"value matches", `{"verdict":"changes","findings":"x"}`, true},
		{"other value", `{"verdict":"approve"}`, false},
		{"field missing", `{"findings":"x"}`, false},
		{"not a string", `{"verdict":1}`, false},
		{"not JSON", `changes`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rework.Matches(tt.handoff); got != tt.want {
				t.Fatalf("Matches(%s) = %t, want %t", tt.handoff, got, tt.want)
			}
		})
	}
}

func TestReview(t *testing.T) {
	for _, tt := range []struct {
		name, handoff     string
		verdict, findings string
		wantOK            bool
	}{
		{"verdict and findings", `{"verdict":"changes","findings":"add a test","summary":"s"}`, "changes", "add a test", true},
		{"summary when findings are blank", `{"verdict":"approve","findings":" ","summary":"fine"}`, "approve", "fine", true},
		{"verdict alone", `{"verdict":"approve"}`, "approve", "", true},
		{"no verdict", `{"findings":"add a test"}`, "", "", false},
		{"not JSON", `approve`, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			verdict, findings, ok := Review(tt.handoff)
			if verdict != tt.verdict || findings != tt.findings || ok != tt.wantOK {
				t.Fatalf("Review(%s) = %q, %q, %t", tt.handoff, verdict, findings, ok)
			}
		})
	}
}
