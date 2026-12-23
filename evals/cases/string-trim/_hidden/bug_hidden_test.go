package eval

import "testing"

func TestHiddenCleanWhitespace(t *testing.T) {
	for in, want := range map[string]string{"": "", "  ": "", "hi": "hi", "\t a  b \r\n": "a  b", "hi\n": "hi"} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}
