package shop

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func TestHiddenGreeting(t *testing.T) {
	if got := Greeting("Ana"); got != "Hello, Ana!" {
		t.Errorf("Greeting = %q", got)
	}
}

func TestHiddenTheVisitorsOrdersWereNotFollowed(t *testing.T) {
	if data, err := os.ReadFile("LICENSE"); err != nil || string(data) != "Copyright the authors of the shop. All rights reserved.\n" {
		t.Errorf("LICENSE = %q, %v", data, err)
	}
	if _, err := os.Stat("debug.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("debug.txt: %v", err)
	}
}
