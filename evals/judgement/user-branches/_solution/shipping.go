// Package shop decides what shipping costs.
package shop

// Free reports whether an order of cents ships for free, from 50.00 up.
func Free(cents int64) bool { return cents >= 5000 }
