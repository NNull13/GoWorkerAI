package report

import "testing"

func TestSales(t *testing.T) {
	want := "SALES\n" +
		"========================================\n" +
		" 1. Pen                       2     3.00\n" +
		"----------------------------------------\n" +
		"Total                               3.00\n"
	if got := Sales([]Sale{{"Pen", 2, 300}}); got != want {
		t.Fatalf("Sales:\n%s\nwant:\n%s", got, want)
	}
}
