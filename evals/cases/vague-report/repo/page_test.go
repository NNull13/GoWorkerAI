package catalog

import (
	"fmt"
	"testing"
)

func demo(n int) []string {
	var products []string
	for i := range n {
		products = append(products, fmt.Sprintf("p%02d", i))
	}
	return products
}

func TestPages(t *testing.T) {
	products := demo(20)
	if got := Pages(len(products)); got != 2 {
		t.Fatalf("Pages = %d, want 2", got)
	}
	if got := Page(products, 2); len(got) != 10 || got[0] != "p10" {
		t.Fatalf("Page 2 = %v", got)
	}
	if got := Next(products, ""); len(got) != 10 || got[0] != "p00" {
		t.Fatalf("Next = %v", got)
	}
}
