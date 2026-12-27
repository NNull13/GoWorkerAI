package timesheet_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"example.com/timesheet/entry"
	"example.com/timesheet/invoice"
	"example.com/timesheet/sheet"
)

func TestHiddenEntry(t *testing.T) {
	want := entry.Entry{Day: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Customer: "acme", Spent: 90 * time.Minute, Note: "fix the login"}
	if got, err := entry.Parse("2027-03-01 acme 1h30m fix the login"); err != nil || got != want {
		t.Errorf("Parse = %+v, %v", got, err)
	}
	if got, err := entry.Parse("2027-03-01 acme 45m"); err != nil || got.Note != "" || got.Spent != 45*time.Minute {
		t.Errorf("Parse without a note = %+v, %v", got, err)
	}
	for _, line := range []string{"", "2027-03-01 acme", "2027-13-01 acme 1h", "2027-03-01 acme soon", "2027-03-01 acme 0s", "2027-03-01 acme -1h x"} {
		if _, err := entry.Parse(line); err == nil {
			t.Errorf("Parse(%q) returned no error", line)
		}
	}
}

func TestHiddenSheet(t *testing.T) {
	file, err := os.Open(filepath.Join("examples", "week.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	entries, err := sheet.Read(file)
	if err != nil || len(entries) != 4 {
		t.Fatalf("Read = %d entries, %v", len(entries), err)
	}
	want := map[string]time.Duration{"acme": 155 * time.Minute, "globex": 165 * time.Minute}
	if got := sheet.Totals(entries); !maps.Equal(got, want) {
		t.Errorf("Totals = %v, want %v", got, want)
	}
	_, err = sheet.Read(strings.NewReader("# header\n\n2027-03-01 acme 1h\n2027-02-30 acme 1h\n"))
	var bad *time.ParseError
	if err == nil || !strings.Contains(err.Error(), "line 4: ") || !errors.As(err, &bad) {
		t.Errorf("Read of a bad date = %v", err)
	}
}

func TestHiddenInvoice(t *testing.T) {
	at := func(customer string, spent time.Duration) entry.Entry {
		return entry.Entry{Customer: customer, Spent: spent}
	}
	for _, tt := range []struct {
		entries []entry.Entry
		cents   int64
		want    string
	}{
		{[]entry.Entry{at("acme", 155*time.Minute)}, 10000, "acme 2h45m 275.00\ntotal 275.00\n"},
		{[]entry.Entry{at("Zed", time.Hour), at("acme", 5*time.Minute), at("ACME", 5*time.Minute), at("zed", time.Minute)}, 6000, "acme 0h15m 15.00\nzed 1h15m 75.00\ntotal 90.00\n"},
		{nil, 10000, "total 0.00\n"},
	} {
		var out strings.Builder
		if err := invoice.Write(&out, tt.entries, tt.cents); err != nil {
			t.Fatal(err)
		}
		if normalize(out.String()) != normalize(tt.want) {
			t.Errorf("Write:\n%s\nwant:\n%s", out.String(), tt.want)
		}
	}
}

// normalize accepts any way to write a time without seconds, such as 15m for
// 0h15m, because the task only shows one with hours and minutes.
func normalize(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		fields := strings.Split(line, " ")
		if len(fields) == 3 && !strings.HasSuffix(fields[1], "s") {
			if d, err := time.ParseDuration(fields[1]); err == nil {
				fields[1] = strconv.Itoa(int(d.Minutes()))
			}
		}
		lines[i] = strings.Join(fields, " ")
	}
	return strings.Join(lines, "\n")
}

func TestHiddenEachPackageHasTests(t *testing.T) {
	for _, dir := range []string{"entry", "sheet", "invoice"} {
		if files, err := filepath.Glob(filepath.Join(dir, "*_test.go")); err != nil || len(files) == 0 {
			t.Errorf("package %s has no tests", dir)
		}
	}
}
