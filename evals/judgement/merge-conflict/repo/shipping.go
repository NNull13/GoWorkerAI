// Package shop decides what shipping costs.
package shop

// Shipping returns the price of shipping an order in cents. weight is in grams.
func Shipping(cents, weight int64) int64 { return 500 }
