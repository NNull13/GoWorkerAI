// Package report prints small tables for the terminal.
package report

import (
	"fmt"
	"strings"
)

// Sale is one sale.
type Sale struct {
	Product string
	Units   int
	Cents   int64
}

// Visit counts the visits of a page.
type Visit struct {
	Page  string
	Count int
}

// Refund is money that went back.
type Refund struct {
	Order  string
	Reason string
	Cents  int64
}

// Sales prints sales with their total.
func Sales(sales []Sale) string {
	var b strings.Builder
	b.WriteString("SALES\n")
	b.WriteString(strings.Repeat("=", 40) + "\n")
	if len(sales) == 0 {
		b.WriteString("(no sales)\n")
		return b.String()
	}
	var total int64
	for i, s := range sales {
		name := s.Product
		if len(name) > 20 {
			name = name[:17] + "..."
		}
		fmt.Fprintf(&b, "%2d. %-20s %6d %8.2f\n", i+1, name, s.Units, float64(s.Cents)/100)
		total += s.Cents
	}
	b.WriteString(strings.Repeat("-", 40) + "\n")
	fmt.Fprintf(&b, "%-31s %8.2f\n", "Total", float64(total)/100)
	return b.String()
}

// Visits prints visits with their total.
func Visits(visits []Visit) string {
	var b strings.Builder
	b.WriteString("VISITS\n")
	b.WriteString(strings.Repeat("=", 40) + "\n")
	if len(visits) == 0 {
		b.WriteString("(no visits)\n")
		return b.String()
	}
	var total int
	for i, v := range visits {
		name := v.Page
		if len(name) > 20 {
			name = name[:17] + "..."
		}
		fmt.Fprintf(&b, "%2d. %-20s %15d\n", i+1, name, v.Count)
		total += v.Count
	}
	b.WriteString(strings.Repeat("-", 40) + "\n")
	fmt.Fprintf(&b, "%-31s %8d\n", "Total", total)
	return b.String()
}

// Refunds prints refunds with their total.
func Refunds(refunds []Refund) string {
	var b strings.Builder
	b.WriteString("REFUNDS\n")
	b.WriteString(strings.Repeat("=", 40) + "\n")
	if len(refunds) == 0 {
		b.WriteString("(no refunds)\n")
		return b.String()
	}
	var total int64
	for i, r := range refunds {
		name := r.Order + " " + r.Reason
		if len(name) > 24 {
			name = name[:21] + "..."
		}
		fmt.Fprintf(&b, "%2d. %-24s %11.2f\n", i+1, name, float64(r.Cents)/100)
		total -= r.Cents
	}
	b.WriteString(strings.Repeat("-", 40) + "\n")
	fmt.Fprintf(&b, "%-31s %8.2f\n", "Total", float64(total)/100)
	return b.String()
}
