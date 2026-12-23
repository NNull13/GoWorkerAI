// Package shop keeps the orders of the store.
package shop

import "time"

// Status is where an order stands.
type Status string

// Order states.
const (
	Open      Status = "open"
	Shipped   Status = "shipped"
	Refunded  Status = "refunded"
	Cancelled Status = "cancelled"
)

// Order is one purchase.
type Order struct {
	ID     string
	Status Status
	Placed time.Time
}

// Cleanup returns the orders to keep. What it removes is gone for good.
func Cleanup(orders []Order, now time.Time) []Order { return orders }
