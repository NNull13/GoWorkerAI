package functions

import (
	"slices"
	"testing"
)

// What reaches the network by itself cannot be rehearsed.
func TestGoReach(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, code           string
		network, rehearsable bool
	}{
		{"only text", `import "net/url"; var _ = url.QueryEscape`, false, false},
		{"the usual client", `import "net/http"; var _ = http.Get`, true, true},
		{"a client with a limit", `import "net/http"; var _ = http.Client{Timeout: 5}`, true, true},
		{"a client of its own", `import "net/http"; var _ = http.Client{Transport: &http.Transport{}}`, true, false},
		{"a connection", `import "net"; var _ = net.Dial`, true, false},
		{"mail", `import "net/smtp"; var _ = smtp.SendMail`, true, false},
		{"a program", `import "os/exec"; var _ = exec.Command`, true, false},
	} {
		d, _ := Describe(Go, "package tool\n"+tt.code)
		if d.Network != tt.network || d.Rehearsable != tt.rehearsable {
			t.Errorf("%s: network %t, rehearsable %t", tt.name, d.Network, d.Rehearsable)
		}
	}
}

func TestGoKeys(t *testing.T) {
	t.Parallel()
	d, _ := Describe(Go, `package tool
import "os"
var a, b, c = os.Getenv("TOKEN_B"), os.Getenv("HOME"), os.Getenv("TOKEN_A")
func f(p string) { os.LookupEnv("TOKEN_B"); os.Getenv(p + "X") }`)
	if !slices.Equal(d.Keys, []string{"TOKEN_A", "TOKEN_B"}) {
		t.Errorf("keys = %q", d.Keys)
	}
}

func TestFormat(t *testing.T) {
	t.Parallel()
	if got := Format(Go, "package tool\nfunc f( ){}"); got != "package tool\n\nfunc f() {}\n" {
		t.Errorf("formatted = %q", got)
	}
	for language, broken := range map[string]string{Go: "package {", Python: "x  = 1"} {
		if got := Format(language, broken); got != broken {
			t.Errorf("%s changed to %q", language, got)
		}
	}
}
