package shop

import (
	"errors"
	"testing"
)

func TestCartTotal(t *testing.T) {
	var c Cart
	for _, line := range []Line{{"pen", 150, 2}, {"pad", 400, 1}} {
		if err := c.Add(line); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Total(); got != 700 {
		t.Fatalf("Total = %d, want 700", got)
	}
}

func TestCartRefusesNoUnits(t *testing.T) {
	var c Cart
	if err := c.Add(Line{"pen", 150, 0}); !errors.Is(err, ErrQuantity) {
		t.Fatalf("Add = %v, want ErrQuantity", err)
	}
}
