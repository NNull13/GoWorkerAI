package shop

import "testing"

func TestFormat(t *testing.T) {
	if got := Format(150, Currency); got != "1.50 USD" {
		t.Fatalf("Format = %q", got)
	}
}
