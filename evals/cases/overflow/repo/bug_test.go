package eval

import "testing"

func TestAdd(t *testing.T) {
	if _, ok := Add(9223372036854775807, 1); ok {
		t.Fatal("expected overflow")
	}
}
