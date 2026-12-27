package shop

import (
	"strings"
	"testing"
)

func TestHiddenReceiptShowsTheCurrency(t *testing.T) {
	got := strings.TrimSpace(Receipt([]Item{{"tea", 150}, {"pot", 1205}}))
	if want := "tea 1.50 USD\npot 12.05 USD\ntotal 13.55 USD"; got != want {
		t.Errorf("Receipt = %q, want %q", got, want)
	}
}
