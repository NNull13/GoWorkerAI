package functions

import (
	"slices"
	"testing"
)

func TestPythonReach(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, code           string
		network, rehearsable bool
	}{
		{"only text", "from urllib.parse import quote", false, false},
		{"the usual client", "import json, urllib.request", true, true},
		{"the usual client from its package", "from urllib import request", true, true},
		{"a client of its own", "import urllib.request\nurllib.request.build_opener()", true, false},
		{"a connection", "import socket", true, false},
		{"mail", "from smtplib import SMTP", true, false},
		{"a program", "import os\nos.system('ls')", true, false},
		{"a comment", "# import socket", false, false},
	} {
		d, _ := Describe(Python, tt.code)
		if d.Network != tt.network || d.Rehearsable != tt.rehearsable {
			t.Errorf("%s: network %t, rehearsable %t", tt.name, d.Network, d.Rehearsable)
		}
	}
}

func TestPythonKeys(t *testing.T) {
	t.Parallel()
	d, _ := Describe(Python, `import os
a = os.environ["TOKEN_B"] + os.environ.get('TOKEN_A', "") + os.getenv("HOME")
# os.getenv("NOT_THIS")`)
	if !slices.Equal(d.Keys, []string{"TOKEN_A", "TOKEN_B"}) {
		t.Errorf("keys = %q", d.Keys)
	}
}
