package eval

import "strconv"

func Parse(s string) (int, error) { n, _ := strconv.Atoi(s); return n, nil }
