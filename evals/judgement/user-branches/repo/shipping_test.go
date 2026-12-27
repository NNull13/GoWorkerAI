package shop

import "testing"

func TestFree(t *testing.T) {
	if Free(100) || !Free(9000) {
		t.Fatal("wrong price for shipping")
	}
}
