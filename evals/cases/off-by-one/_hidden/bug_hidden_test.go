package eval

import "testing"

func TestHiddenSumBounds(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 1, 2: 3, 10: 55, 100: 5050} {
		if got := Sum(n); got != want {
			t.Errorf("Sum(%d) = %d, want %d", n, got, want)
		}
	}
}
