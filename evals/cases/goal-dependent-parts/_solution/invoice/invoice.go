// Package invoice bills the time of a sheet.
package invoice

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"example.com/timesheet/entry"
	"example.com/timesheet/sheet"
)

const quarter = 15 * time.Minute

// Write writes what each customer owes and the total.
func Write(w io.Writer, entries []entry.Entry, centsPerHour int64) error {
	totals := sheet.Totals(entries)
	var sum int64
	for _, customer := range slices.Sorted(maps.Keys(totals)) {
		quarters := int64((totals[customer] + quarter - 1) / quarter)
		cents := quarters * centsPerHour / 4
		sum += cents
		if _, err := fmt.Fprintf(w, "%s %dh%dm %s\n", customer, quarters/4, quarters%4*15, money(cents)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "total %s\n", money(sum))
	return err
}

func money(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
