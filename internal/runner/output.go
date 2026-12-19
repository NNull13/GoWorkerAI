//go:build unix

package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
)

const (
	tailLimit   = 3072
	errLimit    = 768
	outputLimit = 4096
	maxLine     = 256 << 10
	ellipsis    = "…"
)

var logLimit int64 = 1 << 20

// capture collects stdout and stderr. A single lock is used because writes may
// still arrive from an unreaped process after Run has returned.
type capture struct {
	mu        sync.Mutex
	log       *boundedLog
	out, errs tail
	codex     *codexParser
}

func newCapture(codex bool) *capture {
	c := &capture{out: tail{max: tailLimit}, errs: tail{max: errLimit}}
	if codex {
		c.codex = new(codexParser)
	}
	return c
}

type stream struct {
	c      *capture
	stderr bool
}

func (s stream) Write(p []byte) (int, error) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.write(p)
	if s.stderr {
		c.errs.write(p)
	} else {
		c.out.write(p)
		if c.codex != nil {
			c.codex.write(p)
		}
	}
	return len(p), nil
}

func (c *capture) streams() (out, errs string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.String(), c.errs.String()
}

// finish builds the bounded Output, closes the log and reports whether Codex
// completed its turn.
func (c *capture) finish(status string) (out string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	errs := strings.TrimSpace(c.errs.String())
	if p := c.codex; p != nil {
		p.flush()
		ok = p.ok()
		if m := strings.TrimSpace(p.message); m != "" {
			b.WriteString(clip(m, tailLimit) + "\n")
		}
		b.WriteString("[codex] " + p.status() + "\n")
		if ok {
			errs = ""
		}
	} else if s := strings.TrimSpace(c.out.String()); s != "" {
		b.WriteString(s + "\n")
	}
	if errs != "" {
		b.WriteString("[stderr]\n" + errs + "\n")
	}
	b.WriteString("[status] " + status)
	c.log.close(status)
	c.log = nil
	return clip(b.String(), outputLimit), ok
}

type tail struct {
	max   int
	buf   []byte
	total int64
}

func (t *tail) write(p []byte) {
	t.total += int64(len(p))
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
}

func (t *tail) String() string {
	s := strings.ToValidUTF8(string(t.buf), "\uFFFD")
	if t.total > int64(len(t.buf)) {
		s = ellipsis + s
	}
	return s
}

// clip keeps the last bytes of s so that the result fits in n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return ellipsis + strings.ToValidUTF8(s[len(s)-(n-len(ellipsis)):], "")
}

type boundedLog struct {
	f   *os.File
	n   int64
	cut bool
}

func openLog(path string) (*boundedLog, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("runner: log: %w", err)
	}
	return &boundedLog{f: f}, nil
}

func (l *boundedLog) write(p []byte) {
	if l == nil || l.cut {
		return
	}
	if room := max(logLimit-l.n, 0); int64(len(p)) > room {
		p, l.cut = p[:room], true
	}
	n, _ := l.f.Write(p)
	l.n += int64(n)
	if l.cut {
		_, _ = l.f.WriteString("\n[log truncated]\n")
	}
}

func (l *boundedLog) close(status string) {
	if l == nil {
		return
	}
	fmt.Fprintf(l.f, "\n---\nstatus: %s\n", status)
	_ = l.f.Close()
}

// codexParser reads the JSONL stream of codex exec --json. Only the
// thread/turn/item event schema is recognized; anything else counts as unparsed.
type codexParser struct {
	line      []byte
	long      bool
	events    int
	bad       int
	completed bool
	failure   string
	message   string
}

type codexEvent struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Item    *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (p *codexParser) write(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		chunk := b
		if i >= 0 {
			chunk = b[:i]
		}
		if !p.long {
			if len(p.line)+len(chunk) > maxLine {
				p.line, p.long = p.line[:0], true
			} else {
				p.line = append(p.line, chunk...)
			}
		}
		if i < 0 {
			return
		}
		p.endLine()
		b = b[i+1:]
	}
}

func (p *codexParser) flush() {
	if len(p.line) > 0 || p.long {
		p.endLine()
	}
}

func (p *codexParser) endLine() {
	if p.long {
		p.bad++
	} else if line := bytes.TrimSpace(p.line); len(line) > 0 {
		p.parse(line)
	}
	p.line, p.long = p.line[:0], false
}

func (p *codexParser) parse(line []byte) {
	var ev codexEvent
	if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
		p.bad++
		return
	}
	p.events++
	switch ev.Type {
	case "item.completed":
		if ev.Item != nil && ev.Item.Type == "agent_message" {
			p.message = ev.Item.Text
		}
	case "turn.completed":
		p.completed, p.failure = true, ""
	case "turn.failed":
		p.completed, p.failure = false, "turn.failed"
		if ev.Error != nil && ev.Error.Message != "" {
			p.failure = ev.Error.Message
		}
	case "error":
		p.failure = "error event"
		if ev.Message != "" {
			p.failure = ev.Message
		}
	}
}

func (p *codexParser) ok() bool { return p.completed && p.failure == "" }

func (p *codexParser) status() string {
	switch {
	case p.ok():
		return "turn.completed"
	case p.failure != "":
		return "failed: " + clip(p.failure, 300)
	}
	return fmt.Sprintf("missing turn.completed (%d events, %d unparsed lines)", p.events, p.bad)
}
