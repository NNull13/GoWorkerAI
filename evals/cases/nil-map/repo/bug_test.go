package eval

import "testing"

func TestCounts(t *testing.T) {
	if Counts("aa")['a'] != 2 {
		t.Fatal("wrong count")
	}
}
