package triggers

import (
	"testing"
	"time"
)

func TestScheduleCronAndTimezone(t *testing.T) {
	s, err := ParseSchedule("0,15-45/15 9 * * 1-5", "America/Montevideo", All)
	if err != nil {
		t.Fatal(err)
	}
	now := parseTestTime(t, "2026-12-21T12:30:00Z")
	cursor := "2026-12-19T11:59:00Z"
	for _, want := range []string{"2026-12-21T12:00:00Z", "2026-12-21T12:15:00Z", "2026-12-21T12:30:00Z"} {
		result, err := s.Poll(t.Context(), cursor, now)
		if err != nil || result.Item.Key != want {
			t.Fatalf("Poll(%s) = %+v, %v, want %s", cursor, result, err, want)
		}
		cursor = result.Item.Key
	}
}

func TestScheduleDistinguishesRepeatedDSTMinutes(t *testing.T) {
	s, err := ParseSchedule("30 1 * * 7", "America/New_York", All)
	if err != nil {
		t.Fatal(err)
	}
	const first, second = "2026-11-01T05:30:00Z", "2026-11-01T06:30:00Z"
	now := parseTestTime(t, second)
	result, err := s.Poll(t.Context(), "2026-11-01T05:29:00Z", now)
	if err != nil || result.Item.Key != first || result.Item.Fields["local_slot"] != "2026-11-01T01:30:00-04:00" {
		t.Fatalf("first DST slot = %+v, %v", result, err)
	}
	result, err = s.Poll(t.Context(), first, now)
	if err != nil || result.Item.Key != second || result.Item.Fields["local_slot"] != "2026-11-01T01:30:00-05:00" {
		t.Fatalf("second DST slot = %+v, %v", result, err)
	}
}

func TestScheduleSkipAndCronValidation(t *testing.T) {
	s, err := ParseSchedule("0 9 1 * 1", "UTC", Skip)
	if err != nil {
		t.Fatal(err)
	}
	poll, err := s.Poll(t.Context(), "2026-12-01T08:59:00Z", parseTestTime(t, "2026-12-07T09:00:00Z"))
	if err != nil || poll.Skipped != "2026-12-01T09:00:00Z" || poll.Item.Key != "2026-12-07T09:00:00Z" {
		t.Fatalf("day of month or weekday = %+v, %v", poll, err)
	}
	for _, bad := range []string{"* * * *", "60 9 * * *", "*/0 9 * * *", "0 9 * * 6-1", "0 9 * * 1,", "0 9 * * +1"} {
		if _, err := ParseSchedule(bad, "UTC", All); err == nil {
			t.Errorf("accepted cron %q", bad)
		}
	}
	if _, err := ParseSchedule("* * * * *", "Mars/Base", All); err == nil {
		t.Error("accepted invalid timezone")
	}
}

func parseTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestScheduleSkipsSpringForwardGap(t *testing.T) {
	// On 2027-03-14 New York clocks jump from 02:00 to 03:00, so 02:30 does not occur.
	s, err := ParseSchedule("30 2 * * *", "America/New_York", All)
	if err != nil {
		t.Fatal(err)
	}
	const cursor = "2027-03-14T05:00:00Z" // 00:00 EST
	result, err := s.Poll(t.Context(), cursor, parseTestTime(t, "2027-03-14T15:00:00Z"))
	if err != nil || result.Item.Key != "" {
		t.Fatalf("gap day = %+v, %v, want no slot", result, err)
	}
	result, err = s.Poll(t.Context(), cursor, parseTestTime(t, "2027-03-15T12:00:00Z"))
	if err != nil || result.Item.Key != "2027-03-15T06:30:00Z" || result.Item.Fields["local_slot"] != "2027-03-15T02:30:00-04:00" {
		t.Fatalf("day after the gap = %+v, %v", result, err)
	}
}

func TestScheduleCatchUpOnceReportsOlderSlot(t *testing.T) {
	s, err := ParseSchedule("0 * * * *", "UTC", Once)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Poll(t.Context(), "2026-12-21T09:30:00Z", parseTestTime(t, "2026-12-21T12:30:00Z"))
	if err != nil || result.Item.Key != "2026-12-21T12:00:00Z" || result.Skipped != "2026-12-21T11:00:00Z" {
		t.Fatalf("once = %+v, %v", result, err)
	}
	result, err = s.Poll(t.Context(), "2026-12-21T11:30:00Z", parseTestTime(t, "2026-12-21T12:30:00Z"))
	if err != nil || result.Item.Key != "2026-12-21T12:00:00Z" || result.Skipped != "" {
		t.Fatalf("once with one due slot = %+v, %v", result, err)
	}
}

func TestScheduleNext(t *testing.T) {
	from := parseTestTime(t, "2026-12-21T12:00:00Z")
	until := from.AddDate(5, 0, 0)
	for _, tt := range []struct {
		cron, zone string
		want       string
	}{
		{"* * * * *", "UTC", "2026-12-21T12:01:00Z"},
		{"0 12 * * *", "UTC", "2026-12-22T12:00:00Z"},
		{"0 9 * * 1-5", "America/Montevideo", "2026-12-22T12:00:00Z"},
		{"0 0 29 2 *", "UTC", "2028-02-29T00:00:00Z"},
		{"0 0 31 2 *", "UTC", ""},
		{"0 0 31 4,6,9,11 *", "UTC", ""},
		{"0 0 31 2 1", "UTC", "2027-02-01T00:00:00Z"},
		{"30 2 14 3 *", "America/New_York", "2028-03-14T06:30:00Z"},
	} {
		s, err := ParseSchedule(tt.cron, tt.zone, Skip)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if next := s.Next(from, until); !next.IsZero() {
			got = next.UTC().Format(time.RFC3339)
		}
		if got != tt.want {
			t.Errorf("Next(%q) = %q, want %q", tt.cron, got, tt.want)
		}
	}
	s, _ := ParseSchedule("0 9 * * *", "UTC", Skip)
	if !s.Next(from, from.Add(time.Hour)).IsZero() {
		t.Error("found a 09:00 slot within one hour after 12:00")
	}
}

func TestScheduleCursorAheadOfClock(t *testing.T) {
	t.Parallel()
	for _, catchUp := range []string{Skip, Once, All} {
		t.Run(catchUp, func(t *testing.T) {
			t.Parallel()
			s, err := ParseSchedule("* * * * *", "UTC", catchUp)
			if err != nil {
				t.Fatal(err)
			}
			poll, err := s.Poll(t.Context(), "2026-12-21T12:30:00Z", parseTestTime(t, "2026-12-21T12:10:00Z"))
			if err != nil || poll.Item.Key != "" || poll.Skipped != "" || poll.Cursor != "" {
				t.Fatalf("Poll with a clock behind the cursor = %+v, %v, want nothing", poll, err)
			}
		})
	}
}
