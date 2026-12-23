// Package catalog pages through the products of a shop.
package catalog

// PageSize is how many products a page shows.
const PageSize = 10

// Pages returns how many pages n products take. An empty catalog has one.
func Pages(n int) int {
	if n == 0 {
		return 1
	}
	return (n + PageSize - 1) / PageSize
}

// Page returns the products of a page. Pages count from 1; one that does not
// exist is empty.
func Page(products []string, page int) []string {
	if page < 1 || page > Pages(len(products)) {
		return nil
	}
	start := (page - 1) * PageSize
	end := min(start+PageSize, len(products))
	return products[start:end]
}

// Next returns the products after the one named last, for the endless list of
// the app. An unknown name starts from the beginning.
func Next(products []string, last string) []string {
	start := 0
	for i, p := range products {
		if p == last {
			start = i + 1
		}
	}
	return products[start:min(start+PageSize, len(products))]
}
