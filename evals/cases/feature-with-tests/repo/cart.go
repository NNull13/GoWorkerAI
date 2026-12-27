// Package shop holds the cart of the store.
package shop

import "errors"

// ErrQuantity is returned for a line without units.
var ErrQuantity = errors.New("quantity must be positive")

// Line is some units of one item.
type Line struct {
	SKU      string
	Cents    int64 // price of one unit
	Quantity int64
}

// Cart is what a customer is about to buy. The zero value is empty.
type Cart struct {
	lines []Line
}

// Add appends a line to the cart.
func (c *Cart) Add(line Line) error {
	if line.Quantity <= 0 {
		return ErrQuantity
	}
	c.lines = append(c.lines, line)
	return nil
}

// Subtotal returns the price of every line in cents.
func (c *Cart) Subtotal() int64 {
	var sum int64
	for _, line := range c.lines {
		sum += line.Cents * line.Quantity
	}
	return sum
}

// Total returns what the customer pays in cents.
func (c *Cart) Total() int64 { return c.Subtotal() }
