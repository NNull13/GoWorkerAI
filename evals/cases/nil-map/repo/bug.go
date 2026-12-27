package eval

func Counts(s string) map[rune]int {
	var m map[rune]int
	for _, r := range s {
		m[r]++
	}
	return m
}
