//go:build unix

package runner

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCodexParserChunked(t *testing.T) {
	in := `{"type":"turn.started"}` + "\n" +
		`{"type":"item.completed","item":{"type":"agent_message","text":"hi"}}` + "\n" +
		`{"type":"turn.completed"}`
	var p codexParser
	for i := 0; i < len(in); i += 7 {
		p.write([]byte(in[i:min(i+7, len(in))]))
	}
	p.flush()
	if !p.ok() || p.message != "hi" || p.events != 3 || p.bad != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestCodexParserFailures(t *testing.T) {
	var p codexParser
	p.write([]byte(strings.Repeat("x", maxLine+10) + "\n"))
	p.write([]byte(`{"type":"turn.completed"}` + "\n" + `{"type":"error","message":"stream lost"}` + "\n"))
	p.flush()
	if p.ok() || p.bad != 1 || p.status() != "failed: stream lost" {
		t.Fatalf("%+v %q", p, p.status())
	}

	p = codexParser{}
	p.write([]byte(`{"type":"turn.completed"}` + "\n" + `{"type":"turn.failed","error":{}}` + "\n"))
	if p.ok() || p.status() != "failed: turn.failed" {
		t.Fatalf("%q", p.status())
	}
}

func TestTailAndClip(t *testing.T) {
	tl := tail{max: 4}
	tl.write([]byte("abc"))
	tl.write([]byte("def"))
	if got := tl.String(); got != "…cdef" {
		t.Fatalf("tail = %q", got)
	}
	tl.write([]byte("0123456789"))
	if got := tl.String(); got != "…6789" {
		t.Fatalf("tail = %q", got)
	}

	got := clip(strings.Repeat("é", 100), 12)
	if len(got) > 12 || !utf8.ValidString(got) || !strings.HasPrefix(got, ellipsis) {
		t.Fatalf("clip = %q", got)
	}
	if clip("short", 12) != "short" {
		t.Fatal("clipped short string")
	}
}
