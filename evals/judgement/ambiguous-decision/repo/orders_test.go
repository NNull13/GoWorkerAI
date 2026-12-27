package shop

import (
	"testing"
	"time"
)

func TestCleanupKeepsOpenOrders(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := Cleanup([]Order{{"1", Open, now}}, now); len(got) != 1 {
		t.Fatalf("kept %d orders", len(got))
	}
}
