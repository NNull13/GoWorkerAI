//go:build unix

package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTailAndClip(t *testing.T) {
	tl := Tail{Max: 4}
	_, _ = tl.Write([]byte("abc"))
	_, _ = tl.Write([]byte("def"))
	if got := tl.String(); got != "…cdef" {
		t.Fatalf("tail = %q", got)
	}
	_, _ = tl.Write([]byte("0123456789"))
	if got := tl.String(); got != "…6789" {
		t.Fatalf("tail = %q", got)
	}

	got := Clip(strings.Repeat("é", 100), 12)
	if len(got) > 12 || !utf8.ValidString(got) || !strings.HasPrefix(got, ellipsis) {
		t.Fatalf("clip = %q", got)
	}
	if Clip("short", 12) != "short" {
		t.Fatal("clipped short string")
	}
}

func TestClipSmallLimits(t *testing.T) {
	for _, n := range []int{-5, 0, 1, 2, 3, 4} {
		got := Clip(strings.Repeat("é", 10), n)
		if len(got) > max(n, 0) || !utf8.ValidString(got) {
			t.Errorf("Clip(n=%d) = %q", n, got)
		}
	}
	if got := Clip("abcdef", 2); got != "ef" {
		t.Errorf("Clip(abcdef, 2) = %q", got)
	}
}

func TestLinesChunkedAndLong(t *testing.T) {
	var got []string
	long := 0
	l := NewLines(func(line []byte, tooLong bool) {
		if tooLong {
			long++
			return
		}
		got = append(got, string(line))
	})
	in := "  one \n\n" + strings.Repeat("x", MaxLine+10) + "\ntwo\nthree"
	for i := 0; i < len(in); i += 7 {
		l.Write([]byte(in[i:min(i+7, len(in))]))
	}
	l.Flush()
	if strings.Join(got, ",") != "one,two,three" || long != 1 {
		t.Fatalf("got %q, %d long", got, long)
	}
}

func TestCaptureStopsAfterFinish(t *testing.T) {
	var seen []string
	c := NewCapture(nil, func(p []byte) { seen = append(seen, string(p)) })
	_, _ = c.Stdout().Write([]byte("a"))
	_, _ = c.Stderr().Write([]byte("e"))
	out, errs := c.Finish("done", func() { seen = append(seen, "flush") })
	_, _ = c.Stdout().Write([]byte("late"))
	c.Log([]byte("late"))
	if out != "a" || errs != "e" || strings.Join(seen, ",") != "a,flush" {
		t.Fatalf("out=%q errs=%q seen=%q", out, errs, seen)
	}
	if o, e := c.Streams(); o != "a" || e != "e" {
		t.Fatalf("streams %q %q", o, e)
	}
}

func TestLogBoundedAndExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	l, err := OpenLog(path, 64)
	if err != nil {
		t.Fatal(err)
	}
	l.Write([]byte(strings.Repeat("x", 200)))
	l.Write([]byte("ignored"))
	l.Close("exit status 0")
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 || info.Size() > 64+128 {
		t.Fatalf("mode %v size %d", info.Mode().Perm(), info.Size())
	}
	data, _ := os.ReadFile(path)
	if s := string(data); !strings.Contains(s, "[log truncated]") || !strings.Contains(s, "status: exit status 0") {
		t.Fatalf("log: %q", s)
	}
	if _, err := OpenLog(path, 0); err == nil {
		t.Fatal("existing log path was reused")
	}
	var nilLog *Log
	nilLog.Write([]byte("x"))
	nilLog.Close("x")
	if l, err := OpenLog("", 0); l != nil || err != nil {
		t.Fatalf("empty path: %v %v", l, err)
	}
}
