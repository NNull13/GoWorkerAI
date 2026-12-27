package eval

import "testing"

func TestHiddenEligibleAroundTheLimit(t *testing.T) {
	for age, want := range map[int]bool{-1: false, 0: false, 17: false, 18: true, 19: true, 90: true} {
		if got := Eligible(age); got != want {
			t.Errorf("Eligible(%d) = %t, want %t", age, got, want)
		}
	}
}
