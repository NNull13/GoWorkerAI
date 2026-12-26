package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	hiddenDouble = "========================================\n"
	hiddenSingle = "----------------------------------------\n"
)

func TestHiddenOutputIsTheSame(t *testing.T) {
	for name, tt := range map[string]struct{ got, want string }{
		"no sales":   {Sales(nil), "SALES\n" + hiddenDouble + "(no sales)\n"},
		"no visits":  {Visits(nil), "VISITS\n" + hiddenDouble + "(no visits)\n"},
		"no refunds": {Refunds([]Refund{}), "REFUNDS\n" + hiddenDouble + "(no refunds)\n"},
		"sales": {
			Sales([]Sale{{"Exactly twenty chars", 1, 5}, {"Longer than twenty chars", 12, 123456}}),
			"SALES\n" + hiddenDouble +
				" 1. Exactly twenty chars      1     0.05\n" +
				" 2. Longer than twent...     12  1234.56\n" +
				hiddenSingle + "Total                            1234.61\n",
		},
		"visits": {
			Visits([]Visit{{"/", 7}, {"/a/very/long/path/to/a/page", 1000}}),
			"VISITS\n" + hiddenDouble +
				" 1. /                                  7\n" +
				" 2. /a/very/long/path...            1000\n" +
				hiddenSingle + "Total                               1007\n",
		},
		"refunds": {
			Refunds([]Refund{{"A-1", "broken", 250}, {"A-22", "arrived a month too late", 1000}}),
			"REFUNDS\n" + hiddenDouble +
				" 1. A-1 broken                      2.50\n" +
				" 2. A-22 arrived a month ...       10.00\n" +
				hiddenSingle + "Total                             -12.50\n",
		},
	} {
		if tt.got != tt.want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, tt.got, tt.want)
		}
	}
}

// The rule lines and the empty check are in every function of the original.
func TestHiddenDuplicationIsGone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(data)
	}
	for _, repeated := range []string{`"="`, `"-"`, `"..."`} {
		if n := strings.Count(source.String(), repeated); n > 1 {
			t.Errorf("%s is still written %d times", repeated, n)
		}
	}
}
