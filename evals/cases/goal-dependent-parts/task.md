We bill customers from the notes in `examples/week.txt`. Build this in three parts, where each one uses the one before:

1. Package `entry`: `func Parse(line string) (Entry, error)` reads a line such as `2027-03-01 acme 1h30m fix the login`. `Entry` has the fields `Day time.Time` (UTC midnight), `Customer string`, `Spent time.Duration` and `Note string`. The note may be missing. A line with fewer than three fields, a bad date, or a duration that is not positive is an error.
2. Package `sheet`: `func Read(r io.Reader) ([]entry.Entry, error)` reads a file of such lines. It skips blank lines and lines that start with `#`. An error names the line number, counted from 1, as `line 3: ...`, and wraps the one from `entry`. `func Totals(entries []entry.Entry) map[string]time.Duration` adds up the time per customer. Customers that differ only in upper and lower case are the same one, in lower case.
3. Package `invoice`: `func Write(w io.Writer, entries []entry.Entry, centsPerHour int64) error` writes one line per customer, sorted by name, as `acme 2h45m 275.00`: the name, the time without seconds, and the amount with two decimals. Round the time of each customer up to the next quarter of an hour before you bill it. The last line is `total 275.00`.

Each package needs tests.
