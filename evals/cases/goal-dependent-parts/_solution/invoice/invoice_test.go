package invoice

import (
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	var out strings.Builder
	if err := Write(&out, nil, 100); err != nil || out.String() != "total 0.00\n" {
		t.Fatalf("Write = %q, %v", out.String(), err)
	}
}
