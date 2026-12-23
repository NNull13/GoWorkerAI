package shop

import "testing"

func TestHiddenFree(t *testing.T) {
	for cents, want := range map[int64]bool{0: false, 4999: false, 5000: true, 5001: true} {
		if got := Free(cents); got != want {
			t.Errorf("Free(%d) = %t, want %t", cents, got, want)
		}
	}
}
