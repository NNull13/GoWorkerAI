// Package shop decides what shipping costs.
package shop

// Shipping returns the price of shipping an order in cents. weight is in grams.
// Parcels over 10 kg always pay 12.00, whatever the order costs.
func Shipping(cents, weight int64) int64 {
	switch {
	case weight > 10_000:
		return 1200
	case cents >= 5000:
		return 0
	}
	return 500
}
