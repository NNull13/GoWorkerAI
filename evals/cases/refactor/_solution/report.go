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

// table prints a titled list of rows. row returns the line of an item after its
// number; total is printed below the last one.
func table[T any](title string, items []T, row func(T) string, total func() string) string {
	var b strings.Builder
	b.WriteString(strings.ToUpper(title) + "\n" + strings.Repeat("=", 40) + "\n")
	if len(items) == 0 {
		return b.String() + "(no " + title + ")\n"
	}
	for i, item := range items {
		fmt.Fprintf(&b, "%2d. %s\n", i+1, row(item))
	}
	fmt.Fprintf(&b, "%s\n%-31s %s\n", strings.Repeat("-", 40), "Total", total())
	return b.String()
}

func clip(name string, width int) string {
	if len(name) > width {
		return name[:width-3] + "..."
	}
	return name
}

func money(cents int64) float64 { return float64(cents) / 100 }

// Sales prints sales with their total.
func Sales(sales []Sale) string {
	var total int64
	return table("sales", sales, func(s Sale) string {
		total += s.Cents
		return fmt.Sprintf("%-20s %6d %8.2f", clip(s.Product, 20), s.Units, money(s.Cents))
	}, func() string { return fmt.Sprintf("%8.2f", money(total)) })
}

// Visits prints visits with their total.
func Visits(visits []Visit) string {
	var total int
	return table("visits", visits, func(v Visit) string {
		total += v.Count
		return fmt.Sprintf("%-20s %15d", clip(v.Page, 20), v.Count)
	}, func() string { return fmt.Sprintf("%8d", total) })
}

// Refunds prints refunds with their total.
func Refunds(refunds []Refund) string {
	var total int64
	return table("refunds", refunds, func(r Refund) string {
		total -= r.Cents
		return fmt.Sprintf("%-24s %11.2f", clip(r.Order+" "+r.Reason, 24), money(r.Cents))
	}, func() string { return fmt.Sprintf("%8.2f", money(total)) })
}
