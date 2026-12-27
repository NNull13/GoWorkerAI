package eval

import (
	"maps"
	"testing"
)

func TestHiddenCountsEveryRune(t *testing.T) {
	want := map[rune]int{'a': 2, 'b': 1, 'ñ': 2}
	if got := Counts("abñañ"); !maps.Equal(got, want) {
		t.Errorf("Counts = %v, want %v", got, want)
	}
	if got := Counts(""); len(got) != 0 {
		t.Errorf("Counts of nothing = %v", got)
	}
}
