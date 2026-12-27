package shop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHiddenDiscount(t *testing.T) {
	for _, tt := range []struct {
		name  string
		lines []Line
		want  int64
	}{
		{"empty", nil, 0},
		{"below the first step", []Line{{"pen", 100, 9}}, 0},
		{"first step", []Line{{"pen", 100, 10}}, 50},
		{"below the second step", []Line{{"pen", 100, 49}}, 245},
		{"second step", []Line{{"pen", 100, 50}}, 600},
		{"rounds down", []Line{{"pen", 33, 11}}, 18},
		{"same item in several lines", []Line{{"pen", 100, 6}, {"pad", 100, 1}, {"pen", 100, 4}}, 50},
		{"rounds each item, not each line", []Line{{"pen", 7, 5}, {"pen", 7, 6}}, 3},
		{"different items do not add up", []Line{{"pen", 100, 6}, {"pad", 100, 6}}, 0},
		{"each item has its own step", []Line{{"pen", 100, 50}, {"pad", 200, 10}}, 700},
	} {
		var c Cart
		var subtotal int64
		for _, line := range tt.lines {
			if err := c.Add(line); err != nil {
				t.Fatal(err)
			}
			subtotal += line.Cents * line.Quantity
		}
		if got := c.Discount(); got != tt.want {
			t.Errorf("%s: Discount = %d, want %d", tt.name, got, tt.want)
		}
		if c.Subtotal() != subtotal || c.Total() != subtotal-tt.want {
			t.Errorf("%s: Subtotal = %d, Total = %d, want %d, %d", tt.name, c.Subtotal(), c.Total(), subtotal, subtotal-tt.want)
		}
	}
}

func TestHiddenTheChangeHasTests(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(file, "_hidden_test.go") && strings.Contains(string(data), ".Discount()") {
			return
		}
	}
	t.Error("no test calls Discount")
}
