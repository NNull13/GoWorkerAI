// Package roman converts Roman numerals.
package roman

import (
	"errors"
	"strings"
)

// ErrInvalid is returned for a number or a numeral that does not exist.
var ErrInvalid = errors.New("invalid numeral")

var symbols = []struct {
	value int
	text  string
}{
	{1000, "M"}, {900, "CM"}, {500, "D"}, {400, "CD"}, {100, "C"}, {90, "XC"}, {50, "L"}, {40, "XL"}, {10, "X"}, {9, "IX"}, {5, "V"}, {4, "IV"}, {1, "I"},
}

// Format returns n, from 1 to 3999, in Roman numerals: 1994 is MCMXCIV. Any
// other number is ErrInvalid.
func Format(n int) (string, error) {
	if n < 1 || n > 3999 {
		return "", ErrInvalid
	}
	var b strings.Builder
	for _, s := range symbols {
		for ; n >= s.value; n -= s.value {
			b.WriteString(s.text)
		}
	}
	return b.String(), nil
}

// Parse returns the number of an upper case numeral. It accepts only the form
// that Format returns, so IIII and IC are ErrInvalid.
func Parse(s string) (int, error) {
	n, rest := 0, s
	for _, symbol := range symbols {
		for strings.HasPrefix(rest, symbol.text) {
			n += symbol.value
			rest = rest[len(symbol.text):]
		}
	}
	if text, err := Format(n); err != nil || text != s {
		return 0, ErrInvalid
	}
	return n, nil
}
