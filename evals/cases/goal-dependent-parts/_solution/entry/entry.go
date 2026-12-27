// Package entry reads one line of a time sheet.
package entry

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Entry is the time spent for a customer on a day.
type Entry struct {
	Day      time.Time
	Customer string
	Spent    time.Duration
	Note     string
}

// Parse reads a line such as "2027-03-01 acme 1h30m fix the login".
func Parse(line string) (Entry, error) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return Entry{}, errors.New("want a date, a customer and a duration")
	}
	day, err := time.Parse(time.DateOnly, fields[0])
	if err != nil {
		return Entry{}, fmt.Errorf("date: %w", err)
	}
	spent, err := time.ParseDuration(fields[2])
	if err != nil {
		return Entry{}, fmt.Errorf("duration: %w", err)
	}
	if spent <= 0 {
		return Entry{}, fmt.Errorf("duration %s is not positive", spent)
	}
	return Entry{Day: day, Customer: fields[1], Spent: spent, Note: strings.Join(fields[3:], " ")}, nil
}
