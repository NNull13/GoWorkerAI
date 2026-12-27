package shop

import "strings"

// Receipt returns a line for each item and a last one with the total.
func Receipt(items []Item) string {
	var b strings.Builder
	var total int64
	for _, item := range items {
		total += item.Price
		b.WriteString(item.Name + " " + Format(item.Price, Currency) + "\n")
	}
	b.WriteString("total " + Format(total, Currency))
	return b.String()
}
