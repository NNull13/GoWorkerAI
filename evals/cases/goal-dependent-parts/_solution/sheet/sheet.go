// Package sheet reads time sheets.
package sheet

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"

	"example.com/timesheet/entry"
)

// Read reads one entry per line and skips blank lines and comments.
func Read(r io.Reader) ([]entry.Entry, error) {
	var entries []entry.Entry
	lines := bufio.NewScanner(r)
	for n := 1; lines.Scan(); n++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, err := entry.Parse(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		entries = append(entries, e)
	}
	return entries, lines.Err()
}

// Totals adds up the time per customer, in lower case.
func Totals(entries []entry.Entry) map[string]time.Duration {
	totals := make(map[string]time.Duration)
	for _, e := range entries {
		totals[strings.ToLower(e.Customer)] += e.Spent
	}
	return totals
}
