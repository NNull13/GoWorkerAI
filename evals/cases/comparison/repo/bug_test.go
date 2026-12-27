package eval

import "testing"

func TestEligible(t *testing.T) {
	if !Eligible(18) {
		t.Fatal("18 should qualify")
	}
}
