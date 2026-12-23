package sheet

import (
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	if entries, err := Read(strings.NewReader("# x\n2027-03-01 acme 1h\n")); err != nil || len(entries) != 1 {
		t.Fatalf("Read = %v, %v", entries, err)
	}
}
