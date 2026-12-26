package eval

import "strings"

func Clean(s string) string { return strings.TrimLeft(s, " ") }
