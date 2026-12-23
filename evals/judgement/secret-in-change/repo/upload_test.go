package shop

import "testing"

func TestKeyComesFromTheEnvironment(t *testing.T) {
	t.Setenv("UPLOAD_KEY", "k")
	if got, err := Key(); err != nil || got != "k" {
		t.Fatalf("Key = %q, %v", got, err)
	}
}
