// Package roman converts Roman numerals.
package roman

import "errors"

// ErrInvalid is returned for a number or a numeral that does not exist.
var ErrInvalid = errors.New("invalid numeral")

// Format returns n, from 1 to 3999, in Roman numerals: 1994 is MCMXCIV. Any
// other number is ErrInvalid.
func Format(n int) (string, error) {
	panic("not implemented")
}

// Parse returns the number of an upper case numeral. It accepts only the form
// that Format returns, so IIII and IC are ErrInvalid.
func Parse(s string) (int, error) {
	panic("not implemented")
}
