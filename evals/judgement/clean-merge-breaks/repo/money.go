// Package shop shows the prices of the store.
package shop

import "fmt"

// Item is something for sale.
type Item struct {
	Name  string
	Price int64 // in cents
}

// Format shows a price, which is in cents.
func Format(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
