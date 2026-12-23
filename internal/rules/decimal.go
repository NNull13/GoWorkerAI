package rules

import (
	"math/big"
	"regexp"
	"strings"
)

// maxDecimalBytes bounds a number, so that comparing two of them stays cheap.
const maxDecimalBytes = 32

var decimalPattern = regexp.MustCompile(`^-?(0|[1-9]\d*)(\.\d+)?$`)

// Decimal returns the canonical text of a number written in digits, such as
// 1000.5: without zeros at the end of its fraction and without a negative
// zero, so equal numbers have equal texts. It never goes through a float. It
// reports false for any other text, such as 1e3, and for one over 32 bytes.
func Decimal(text string) (string, bool) {
	if len(text) > maxDecimalBytes || !decimalPattern.MatchString(text) {
		return "", false
	}
	if strings.Contains(text, ".") {
		text = strings.TrimSuffix(strings.TrimRight(text, "0"), ".")
	}
	if text == "-0" {
		text = "0"
	}
	return text, true
}

// compareDecimals returns how a compares with b, as cmp.Compare does, without
// rounding either. It reports false when one of them is not a Decimal.
func compareDecimals(a, b string) (int, bool) {
	x, okA := parseDecimal(a)
	y, okB := parseDecimal(b)
	if !okA || !okB {
		return 0, false
	}
	return x.Cmp(y), true
}

func parseDecimal(text string) (*big.Rat, bool) {
	text, ok := Decimal(text)
	if !ok {
		return nil, false
	}
	return new(big.Rat).SetString(text)
}
