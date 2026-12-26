package rules

import (
	"strings"
	"testing"
)

func TestDecimal(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ text, want string }{
		{"0", "0"}, {"-0", "0"}, {"-0.00", "0"}, {"100", "100"}, {"1000.50", "1000.5"}, {"1000.00", "1000"},
		{"-12.340", "-12.34"}, {"0.1", "0.1"}, {"12345678901234567890.01", "12345678901234567890.01"},
		{strings.Repeat("9", 32), strings.Repeat("9", 32)},
		{"", ""}, {"1e3", ""}, {"1E-3", ""}, {"01", ""}, {".5", ""}, {"5.", ""}, {"+5", ""}, {"1,5", ""}, {" 1", ""}, {"1\n", ""},
		{"0x10", ""}, {"NaN", ""}, {"Inf", ""}, {"1/3", ""}, {"--1", ""}, {strings.Repeat("9", 33), ""},
	} {
		t.Run(tt.text, func(t *testing.T) {
			t.Parallel()
			if got, ok := Decimal(tt.text); got != tt.want || ok != (tt.want != "") {
				t.Errorf("Decimal(%q) = %q, %t, want %q", tt.text, got, ok, tt.want)
			}
		})
	}
}
