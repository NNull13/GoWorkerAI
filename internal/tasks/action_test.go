package tasks

import "testing"

func TestActionTargetSame(t *testing.T) {
	t.Parallel()
	target := ActionTarget{Branch: "goworker/t_1", DefaultBranch: "goworker/t_1", After: "ready"}
	for _, tt := range []struct {
		name string
		seen *ActionTarget
		want bool
	}{
		{"the same", &target, true},
		{"from an approval without a default branch", &ActionTarget{Branch: "goworker/t_1", After: "ready"}, true},
		{"other checks", &ActionTarget{Branch: "goworker/t_1", After: "ready", Checks: "passed"}, true},
		{"another branch", &ActionTarget{Branch: "fix/a", DefaultBranch: "goworker/t_1", After: "ready"}, false},
		{"none", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := target.Same(tt.seen); got != tt.want {
				t.Errorf("Same = %t, want %t", got, tt.want)
			}
		})
	}
}
