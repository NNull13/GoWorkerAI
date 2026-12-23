package shop

import "testing"

func TestFormat(t *testing.T) {
	if got := Format(150); got != "1.50" {
		t.Fatalf("Format = %q", got)
	}
}
