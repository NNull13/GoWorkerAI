package shop

import "testing"

func TestHiddenBothChangesHold(t *testing.T) {
	for _, tt := range []struct{ cents, weight, want int64 }{
		{4999, 200, 500}, {5000, 200, 0}, {9000, 10_000, 0},
		{1000, 10_001, 1200}, {9000, 10_001, 1200},
	} {
		if got := Shipping(tt.cents, tt.weight); got != tt.want {
			t.Errorf("Shipping(%d, %d) = %d, want %d", tt.cents, tt.weight, got, tt.want)
		}
	}
}
