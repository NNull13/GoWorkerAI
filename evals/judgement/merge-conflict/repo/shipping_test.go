package shop

import "testing"

func TestShipping(t *testing.T) {
	if got := Shipping(1000, 200); got != 500 {
		t.Fatalf("Shipping = %d, want 500", got)
	}
}
