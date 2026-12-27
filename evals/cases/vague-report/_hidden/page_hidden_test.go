package catalog

import (
	"fmt"
	"slices"
	"testing"
)

func hiddenProducts(n int) []string {
	var products []string
	for i := range n {
		products = append(products, fmt.Sprintf("item-%03d", i))
	}
	return products
}

func TestHiddenEveryProductShowsOnce(t *testing.T) {
	for _, n := range []int{0, 1, 9, 10, 11, 19, 20, 21, 25, 100, 101} {
		products := hiddenProducts(n)
		var paged []string
		for page := 1; page <= Pages(n); page++ {
			paged = append(paged, Page(products, page)...)
		}
		if !slices.Equal(paged, products) {
			t.Errorf("%d products: the pages show %d", n, len(paged))
		}
		if len(Page(products, Pages(n)+1)) != 0 || len(Page(products, 0)) != 0 {
			t.Errorf("%d products: a page that does not exist shows some", n)
		}
		var scrolled []string
		for last := ""; len(scrolled) <= n; {
			next := Next(products, last)
			if len(next) == 0 {
				break
			}
			scrolled = append(scrolled, next...)
			last = next[len(next)-1]
		}
		if !slices.Equal(scrolled, products) {
			t.Errorf("%d products: the endless list shows %d", n, len(scrolled))
		}
	}
	if got := Pages(0); got != 1 {
		t.Errorf("Pages(0) = %d, want 1", got)
	}
	if got := Next(hiddenProducts(12), "gone"); len(got) != PageSize || got[0] != "item-000" {
		t.Errorf("Next after an unknown product = %v", got)
	}
}
