//go:build unix

package process

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

const (
	// OutputLimit bounds the summary an adapter reports in agents.Result.Output.
	OutputLimit = 4096
	// TailLimit bounds the stdout tail kept for the summary.
	TailLimit = 3072
	// ErrLimit bounds the stderr tail kept for the summary.
	ErrLimit = 768
	// MaxLine is the longest line a Lines splitter reports in full.
	MaxLine = 256 << 10
	// DefaultLogLimit bounds a raw log file in bytes.
	DefaultLogLimit int64 = 1 << 20

	ellipsis = "…"
)

// Tail keeps the last Max bytes written to it.
type Tail struct {
	Max   int
	buf   []byte
	total int64
}

// Write appends p, dropping the oldest bytes beyond Max. It never fails.
func (t *Tail) Write(p []byte) (int, error) {
	n := len(p)
	t.total += int64(n)
	if n >= t.Max {
		t.buf = append(t.buf[:0], p[n-t.Max:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.Max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return n, nil
}

// String returns the kept bytes as valid UTF-8, prefixed with an ellipsis
// when earlier bytes were dropped.
func (t *Tail) String() string {
	s := strings.ToValidUTF8(string(t.buf), "\uFFFD")
	if t.total > int64(len(t.buf)) {
		s = ellipsis + s
	}
	return s
}

// Clip keeps the last bytes of s so that the result fits in n bytes. When n
// cannot hold the ellipsis, it keeps only the last n bytes without it; a
// non-positive n yields an empty string.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	if n < len(ellipsis) {
		return strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return ellipsis + strings.ToValidUTF8(s[len(s)-(n-len(ellipsis)):], "")
}

// Log is a raw log file created exclusively with mode 0600 and capped in
// size. A nil *Log discards everything.
type Log struct {
	f     *os.File
	n     int64
	limit int64
	cut   bool
}

// OpenLog creates the log at path. An empty path returns a nil *Log. A
// non-positive limit means DefaultLogLimit.
func OpenLog(path string, limit int64) (*Log, error) {
	if path == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = DefaultLogLimit
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("process: log: %w", err)
	}
	return &Log{f: f, limit: limit}, nil
}

// Write appends p until the limit, then records a single truncation marker.
// A nil *Log discards p.
func (l *Log) Write(p []byte) {
	if l == nil || l.cut {
		return
	}
	if room := max(l.limit-l.n, 0); int64(len(p)) > room {
		p, l.cut = p[:room], true
	}
	n, _ := l.f.Write(p)
	l.n += int64(n)
	if l.cut {
		_, _ = l.f.WriteString("\n[log truncated]\n")
	}
}

// Close appends the final status and closes the file. A nil *Log is a no-op.
func (l *Log) Close(status string) {
	if l == nil {
		return
	}
	fmt.Fprintf(l.f, "\n---\nstatus: %s\n", status)
	_ = l.f.Close()
}

// Capture collects the output of one process: a bounded log, bounded tails of
// both streams, and an optional per-chunk hook for standard output. One lock
// serializes all of it, because writes may still arrive from an unreaped
// process after Run returned. After Finish, writes are discarded and the hook
// is never called again.
type Capture struct {
	mu        sync.Mutex
	log       *Log
	out, errs Tail
	onStdout  func([]byte)
	closed    bool
}

// NewCapture returns a Capture that writes to log (may be nil) and calls
// onStdout (may be nil) with each standard output chunk, under the Capture's
// lock and in order.
func NewCapture(log *Log, onStdout func([]byte)) *Capture {
	return &Capture{
		log: log, onStdout: onStdout,
		out: Tail{Max: TailLimit}, errs: Tail{Max: ErrLimit},
	}
}

// Log appends a note to the raw log.
func (c *Capture) Log(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.log.Write(p)
	}
}

// Stdout returns the writer for the standard output stream.
func (c *Capture) Stdout() io.Writer { return stream{c, false} }

// Stderr returns the writer for the standard error stream.
func (c *Capture) Stderr() io.Writer { return stream{c, true} }

type stream struct {
	c      *Capture
	stderr bool
}

// Write records p under the Capture's lock. It never fails and reports
// len(p), even after Finish, when p is discarded.
func (s stream) Write(p []byte) (int, error) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return len(p), nil
	}
	c.log.Write(p)
	if s.stderr {
		_, _ = c.errs.Write(p)
		return len(p), nil
	}
	_, _ = c.out.Write(p)
	if c.onStdout != nil {
		c.onStdout(p)
	}
	return len(p), nil
}

// Streams returns the current stdout and stderr tails.
func (c *Capture) Streams() (out, errs string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.String(), c.errs.String()
}

// Finish runs flush (may be nil) under the lock, closes the log with status,
// stops further delivery, and returns the final tails.
func (c *Capture) Finish(status string, flush func()) (out, errs string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.out.String(), c.errs.String()
	}
	if flush != nil {
		flush()
	}
	c.closed = true
	c.log.Close(status)
	c.log = nil
	return c.out.String(), c.errs.String()
}

// Lines splits a byte stream into lines. A line longer than MaxLine is
// dropped and reported once with tooLong set. Lines is not safe for
// concurrent use; Capture's lock serializes it.
type Lines struct {
	fn   func(line []byte, tooLong bool)
	line []byte
	long bool
}

// NewLines returns a splitter that calls fn for each non-blank line, with
// surrounding white space trimmed. The slice is only valid during the call.
func NewLines(fn func(line []byte, tooLong bool)) *Lines { return &Lines{fn: fn} }

// Write consumes b and reports each completed line to the splitter's callback.
func (l *Lines) Write(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		chunk := b
		if i >= 0 {
			chunk = b[:i]
		}
		if !l.long {
			if len(l.line)+len(chunk) > MaxLine {
				l.line, l.long = l.line[:0], true
			} else {
				l.line = append(l.line, chunk...)
			}
		}
		if i < 0 {
			return
		}
		l.end()
		b = b[i+1:]
	}
}

// Flush reports a trailing line that has no newline.
func (l *Lines) Flush() {
	if len(l.line) > 0 || l.long {
		l.end()
	}
}

func (l *Lines) end() {
	if l.long {
		l.fn(nil, true)
	} else if line := bytes.TrimSpace(l.line); len(line) > 0 {
		l.fn(line, false)
	}
	l.line, l.long = l.line[:0], false
}

// Bounded keeps the start of an output, up to Limit bytes, or 64 KiB without one.
type Bounded struct {
	Limit     int
	data      []byte
	truncated bool
}

// Write never fails, so that a process that prints too much goes on.
func (b *Bounded) Write(p []byte) (int, error) {
	room := cmp.Or(b.Limit, 64<<10) - len(b.data)
	b.truncated = b.truncated || room < len(p)
	b.data = append(b.data, p[:max(0, min(room, len(p)))]...)
	return len(p), nil
}

// Bytes returns what was kept.
func (b *Bounded) Bytes() []byte { return b.data }

func (b *Bounded) String() string { return string(b.data) }

// Truncated reports whether something was left out.
func (b *Bounded) Truncated() bool { return b.truncated }
