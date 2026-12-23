package roman

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestHiddenRoman(t *testing.T) {
	for n, want := range map[int]string{1: "I", 4: "IV", 9: "IX", 14: "XIV", 40: "XL", 90: "XC", 400: "CD", 944: "CMXLIV", 1994: "MCMXCIV", 3999: "MMMCMXCIX"} {
		if got, err := Format(n); err != nil || got != want {
			t.Errorf("Format(%d) = %q, %v, want %q", n, got, err, want)
		}
	}
	for n := 1; n <= 3999; n++ {
		text, err := Format(n)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Parse(text); err != nil || got != n {
			t.Fatalf("Parse(%q) = %d, %v, want %d", text, got, err, n)
		}
	}
	for _, n := range []int{-1, 0, 4000} {
		if _, err := Format(n); !errors.Is(err, ErrInvalid) {
			t.Errorf("Format(%d) = %v, want ErrInvalid", n, err)
		}
	}
	for _, s := range []string{"", "IIII", "IC", "VX", "iv", "MMMM", "XIVI", "I I", "IXIX"} {
		if n, err := Parse(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%q) = %d, %v, want ErrInvalid", s, n, err)
		}
	}
}

func TestHiddenHasTests(t *testing.T) {
	if files, err := filepath.Glob("*_test.go"); err != nil || len(files) < 2 {
		t.Error("the package has no tests of its own")
	}
}
