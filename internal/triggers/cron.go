// Package triggers contains source and input-mapping logic without I/O.
package triggers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	// Embed the IANA database so timezones resolve on hosts without one.
	_ "time/tzdata"
)

// Manifest names of the sources without a file of their own, and of what a
// schedule does with the slots it missed.
const (
	ScheduleSource = "schedule"
	FireSource     = "fire"
	Skip           = "skip"
	Once           = "once"
	All            = "all"
)

// Item identifies one source event and the fields exposed to input templates.
type Item struct {
	Key    string
	Fields map[string]any
	// Refused says why the item can start nothing. The trigger passes over it.
	Refused string
	// Title, By and At let a person recognize the item: its subject, who wrote
	// it and when.
	Title, By string
	At        time.Time
}

// MaxRecent is how many items a trial of a source looks at.
const MaxRecent = 10

// Reasons of an item that its source refuses.
const (
	RefusedSender       = "sender_not_allowed"
	RefusedVerification = "sender_not_verified"
	RefusedPullRequest  = "pull_request"
	RefusedClosedIssue  = "issue_closed"
	RefusedActor        = "not_collaborator"
	RefusedAuthor       = "author_not_collaborator"
	RefusedDraft        = "draft"
	RefusedOwnDelivery  = "own_delivery"
)

// Poll reports the next item and, when catch-up passes over missed slots, the
// latest slot it passed over. Without an item, a non-empty Cursor moves the
// cursor past events the source examined and did not accept.
type Poll struct {
	Item    Item
	Skipped string
	Cursor  string
}

// Source discovers the next item after a durable cursor.
type Source interface {
	Poll(ctx context.Context, cursor string, now time.Time) (Poll, error)
	// Resolve rebuilds the pending item of a key that Poll reported after cursor.
	Resolve(ctx context.Context, key, cursor string) (Item, error)
}

type field struct {
	mask     uint64
	wildcard bool
}

func (f field) matches(n int) bool { return f.mask&(1<<n) != 0 }

// Schedule matches minute slots in an IANA timezone. Slot keys are UTC.
type Schedule struct {
	minute, hour, day, month, weekday field
	location                          *time.Location
	catchUp                           string
}

// ParseSchedule accepts numeric five-field cron with lists, ranges and steps.
func ParseSchedule(expr, zone, catchUp string) (*Schedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return nil, errors.New("cron requires five fields")
	}
	if zone == "Local" {
		return nil, errors.New("timezone must name an IANA location")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	switch catchUp {
	case Skip, Once, All:
	default:
		return nil, errors.New("catch_up must be skip, once, or all")
	}

	s := &Schedule{location: loc, catchUp: catchUp}
	fields := []*field{&s.minute, &s.hour, &s.day, &s.month, &s.weekday}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, part := range parts {
		f, err := parseField(part, bounds[i][0], bounds[i][1])
		if err != nil {
			return nil, fmt.Errorf("cron field %d: %w", i+1, err)
		}
		*fields[i] = f
	}
	// Both 0 and 7 represent Sunday.
	if s.weekday.matches(7) {
		s.weekday.mask |= 1
	}
	return s, nil
}

func parseField(value string, minValue, maxValue int) (field, error) {
	var f field
	for entry := range strings.SplitSeq(value, ",") {
		base, rawStep, stepped := strings.Cut(entry, "/")
		step := 1
		if stepped {
			n, ok := boundedInt(rawStep, 1, maxValue-minValue+1)
			if !ok {
				return field{}, fmt.Errorf("invalid step %q", rawStep)
			}
			step = n
		}
		first, last := minValue, maxValue
		if base == "*" {
			f.wildcard = true
		} else {
			lo, hi, isRange := strings.Cut(base, "-")
			var ok bool
			first, ok = boundedInt(lo, minValue, maxValue)
			if !ok {
				return field{}, fmt.Errorf("invalid value %q", lo)
			}
			switch {
			case isRange:
				last, ok = boundedInt(hi, first, maxValue)
				if !ok {
					return field{}, fmt.Errorf("invalid range %q", base)
				}
			case !stepped:
				last = first
			}
		}
		for n := first; n <= last; n += step {
			f.mask |= 1 << n
		}
	}
	return f, nil
}

func boundedInt(value string, lo, hi int) (int, bool) {
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(value)
	return n, err == nil && n >= lo && n <= hi
}

func (s *Schedule) matches(slot time.Time) bool {
	local := slot.In(s.location)
	return s.matchesDate(local.Day(), local.Month(), local.Weekday()) && s.hour.matches(local.Hour()) && s.minute.matches(local.Minute())
}

// matchesDate applies cron's rule that a restricted day of month and a
// restricted weekday match when either one does.
func (s *Schedule) matchesDate(dayOfMonth int, month time.Month, weekday time.Weekday) bool {
	day, wday := s.day.matches(dayOfMonth), s.weekday.matches(int(weekday))
	matchesDay := day && wday
	if !s.day.wildcard && !s.weekday.wildcard {
		matchesDay = day || wday
	}
	return matchesDay && s.month.matches(int(month))
}

// Next returns the first slot strictly after the after time and no later than
// until, or the zero time. It walks calendar days, so it stays fast over years.
// It ignores local times that a daylight-saving gap skips, and counts a
// repeated one once.
func (s *Schedule) Next(after, until time.Time) time.Time {
	start := after.In(s.location)
	for i := 0; ; i++ {
		// Noon UTC names each calendar date without daylight-saving effects.
		date := time.Date(start.Year(), start.Month(), start.Day()+i, 12, 0, 0, 0, time.UTC)
		if time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, s.location).After(until) {
			return time.Time{}
		}
		if !s.matchesDate(date.Day(), date.Month(), date.Weekday()) {
			continue
		}
		for hour := range 24 {
			for minute := range 60 {
				if !s.hour.matches(hour) || !s.minute.matches(minute) {
					continue
				}
				slot := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, s.location)
				if slot.Hour() == hour && slot.Minute() == minute && slot.After(after) && !slot.After(until) {
					return slot
				}
			}
		}
	}
}

// Poll examines whole minutes strictly after cursor and through now.
func (s *Schedule) Poll(ctx context.Context, cursor string, now time.Time) (Poll, error) {
	after, err := time.Parse(time.RFC3339, cursor)
	if err != nil {
		return Poll{}, fmt.Errorf("parse schedule cursor: %w", err)
	}
	current := now.UTC().Truncate(time.Minute)
	first := after.UTC().Truncate(time.Minute).Add(time.Minute)
	if current.Before(first) {
		return Poll{}, nil
	}

	switch s.catchUp {
	case Skip:
		var p Poll
		slot, err := s.find(ctx, current.Add(-time.Minute), first, -time.Minute)
		if !slot.IsZero() {
			p.Skipped = slot.Format(time.RFC3339)
		}
		if s.matches(current) {
			p.Item = s.item(current)
		}
		return p, err
	case Once:
		slot, err := s.find(ctx, current, first, -time.Minute)
		if err != nil || slot.IsZero() {
			return Poll{}, err
		}
		p := Poll{Item: s.item(slot)}
		older, err := s.find(ctx, slot.Add(-time.Minute), first, -time.Minute)
		if !older.IsZero() {
			p.Skipped = older.Format(time.RFC3339)
		}
		return p, err
	default:
		slot, err := s.find(ctx, first, current, time.Minute)
		return Poll{Item: s.item(slot)}, err
	}
}

func (s *Schedule) find(ctx context.Context, from, through time.Time, step time.Duration) (time.Time, error) {
	for slot := from; (step > 0 && !slot.After(through)) || (step < 0 && !slot.Before(through)); slot = slot.Add(step) {
		if err := ctx.Err(); err != nil {
			return time.Time{}, err
		}
		if s.matches(slot) {
			return slot, nil
		}
	}
	return time.Time{}, nil
}

// Upcoming returns the next slots after now.
func (s *Schedule) Upcoming(now time.Time, count int) []Item {
	var items []Item
	until := now.AddDate(5, 0, 0)
	for slot := s.Next(now, until); !slot.IsZero() && len(items) < count; slot = s.Next(slot, until) {
		items = append(items, s.item(slot))
	}
	return items
}

// Now returns the slot of this minute, whether the cron has it or not. When it
// does, both are the same item.
func (s *Schedule) Now(now time.Time) Item { return s.item(now.UTC().Truncate(time.Minute)) }

// Resolve reconstructs a pending schedule slot from its durable key.
func (s *Schedule) Resolve(_ context.Context, key, _ string) (Item, error) { return s.Item(key) }

// Item reconstructs a pending schedule slot from its durable key.
func (s *Schedule) Item(key string) (Item, error) {
	slot, err := time.Parse(time.RFC3339, key)
	if err != nil {
		return Item{}, err
	}
	return s.item(slot), nil
}

func (s *Schedule) item(slot time.Time) Item {
	if slot.IsZero() {
		return Item{}
	}
	key := slot.UTC().Format(time.RFC3339)
	return Item{Key: key, At: slot, Fields: map[string]any{
		"slot": key, "local_slot": slot.In(s.location).Format(time.RFC3339),
	}}
}
