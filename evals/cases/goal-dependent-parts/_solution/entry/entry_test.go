package entry

import "testing"

func TestParse(t *testing.T) {
	if e, err := Parse("2027-03-01 acme 1h"); err != nil || e.Customer != "acme" {
		t.Fatalf("Parse = %+v, %v", e, err)
	}
}
