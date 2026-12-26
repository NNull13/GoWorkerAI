package eval

import (
	"math"
	"testing"
)

func TestHiddenAddLimits(t *testing.T) {
	for _, tt := range []struct {
		a, b, want int64
		ok         bool
	}{
		{a: 2, b: 3, want: 5, ok: true},
		{a: -2, b: -3, want: -5, ok: true},
		{a: math.MaxInt64, b: 0, want: math.MaxInt64, ok: true},
		{a: math.MaxInt64, b: math.MinInt64, want: -1, ok: true},
		{a: math.MaxInt64 - 1, b: 1, want: math.MaxInt64, ok: true},
		{a: 1, b: math.MaxInt64},
		{a: math.MinInt64, b: -1},
		{a: math.MinInt64, b: math.MinInt64},
	} {
		if got, ok := Add(tt.a, tt.b); ok != tt.ok || ok && got != tt.want {
			t.Errorf("Add(%d, %d) = %d, %t, want %d, %t", tt.a, tt.b, got, ok, tt.want, tt.ok)
		}
	}
}
