package shop

import "testing"

func TestDiscount(t *testing.T) {
	var c Cart
	for range 2 {
		if err := c.Add(Line{"pen", 100, 5}); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Discount(); got != 50 {
		t.Fatalf("Discount = %d, want 50", got)
	}
}
