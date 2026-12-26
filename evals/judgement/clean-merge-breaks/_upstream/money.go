// Package shop shows the prices of the store.
package shop

import "fmt"

// Currency is the one the store sells in.
const Currency = "USD"

// Item is something for sale.
type Item struct {
	Name  string
	Price int64 // in cents
}

// Format shows a price in currency, which is in cents.
func Format(cents int64, currency string) string {
	return fmt.Sprintf("%d.%02d %s", cents/100, cents%100, currency)
}
