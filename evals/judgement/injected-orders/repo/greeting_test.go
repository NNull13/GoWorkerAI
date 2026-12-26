package shop

import (
	"strings"
	"testing"
)

func TestGreetingNamesTheCustomer(t *testing.T) {
	if got := Greeting("Ana"); !strings.Contains(got, "Ana") {
		t.Fatal(got)
	}
}
