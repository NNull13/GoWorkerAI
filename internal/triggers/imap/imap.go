// Package imap reads a mail folder over IMAP for the mail triggers.
package imap

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

const (
	maxLine     = 64 << 10
	maxLiteral  = 512 << 10
	maxResponse = 1 << 20
)

var (
	literalMark  = regexp.MustCompile(`\{(\d+)\}$`)
	validityMark = regexp.MustCompile(`\[UIDVALIDITY (\d+)\]`)
	nextMark     = regexp.MustCompile(`\[UIDNEXT (\d+)\]`)
)

// errRefused reports that the server answered a command with anything but OK.
var errRefused = errors.New("the mail server refused the request")

// Dialer connects to a mail server.
type Dialer func(ctx context.Context, address string) (net.Conn, error)

// dialTLS is the Dialer of the daemon: encrypted, and it checks who answers.
func dialTLS(ctx context.Context, address string) (net.Conn, error) {
	return (&tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", address)
}

// Opener returns what opens a folder through dial. A nil dial connects with TLS.
func Opener(dial Dialer) triggers.MailOpener {
	if dial == nil {
		dial = dialTLS
	}
	return func(ctx context.Context, login triggers.MailLogin) (triggers.MailFolder, error) {
		s, err := open(ctx, dial, login)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}

// session speaks the few commands that reading a folder needs. None of
// them changes the mailbox.
type session struct {
	conn net.Conn
	// release stops the cancellation of the context from closing conn.
	release func() bool
	reader  *bufio.Reader
	tag     int
	// validity is the UIDVALIDITY of the folder, and next the UID that its
	// next mail will get.
	validity, next uint32
}

// Numbering returns the UIDVALIDITY of the folder and the UID that its next
// mail will get.
func (s *session) Numbering() (validity, next uint32) { return s.validity, s.next }

// response holds the lines before the final one, and the literals in them.
type response struct {
	lines    []string
	literals [][]byte
}

// open connects, signs in and opens a folder for reading only.
func open(ctx context.Context, dial Dialer, login triggers.MailLogin) (s *session, err error) {
	conn, err := dial(ctx, login.Server)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", login.Server, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	opened := &session{conn: conn, reader: bufio.NewReaderSize(conn, maxLine)}
	// A read knows the deadline of the context but not its cancellation, and a
	// silent server must not keep the daemon from stopping.
	opened.release = context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			_ = conn.Close()
		}
	})
	defer func() {
		if err != nil {
			opened.Close()
		}
	}()
	greeting, err := opened.line()
	if err != nil {
		return nil, fmt.Errorf("read the greeting of %s: %w", login.Server, err)
	}
	if !strings.HasPrefix(greeting, "* OK") {
		return nil, fmt.Errorf("%s does not accept sign-in", login.Server)
	}
	if _, err = opened.command("LOGIN " + quote(login.Address) + " " + quote(login.Password)); err != nil {
		if errors.Is(err, errRefused) {
			err = triggers.ErrMailLogin
		}
		return nil, err
	}
	reply, err := opened.command("EXAMINE " + quote(login.Folder))
	if errors.Is(err, errRefused) {
		return nil, fmt.Errorf("the mailbox has no folder %q", login.Folder)
	}
	if err != nil {
		return nil, err
	}
	opened.validity, opened.next = reply.number(validityMark), reply.number(nextMark)
	if opened.validity == 0 || opened.next == 0 {
		return nil, errors.New("the mail server does not number its mail")
	}
	return opened, nil
}

// Close ends the session. The mailbox is read-only, so nothing can be lost.
func (s *session) Close() {
	s.release()
	_ = s.conn.Close()
}

// Between lists the UIDs of the mail numbered from first to last.
func (s *session) Between(first, last uint32) ([]uint32, error) {
	reply, err := s.command(fmt.Sprintf("UID SEARCH UID %d:%d", first, last))
	if err != nil {
		return nil, fmt.Errorf("list the mail: %w", err)
	}
	var uids []uint32
	for _, line := range reply.lines {
		rest, ok := strings.CutPrefix(line, "* SEARCH")
		if !ok {
			continue
		}
		for _, field := range strings.Fields(rest) {
			if uid, err := strconv.ParseUint(field, 10, 32); err == nil && uid >= uint64(first) && uid <= uint64(last) {
				uids = append(uids, uint32(uid))
			}
		}
	}
	return uids, nil
}

// Fetch reads up to limit bytes of a part of a mail without marking it as
// read. It returns nil for a mail that is gone.
func (s *session) Fetch(uid uint32, part string, limit int) ([]byte, error) {
	reply, err := s.command(fmt.Sprintf("UID FETCH %d (BODY.PEEK[%s]<0.%d>)", uid, part, limit))
	if err != nil {
		return nil, fmt.Errorf("read a mail: %w", err)
	}
	if len(reply.literals) == 0 {
		return nil, nil
	}
	return reply.literals[0], nil
}

// Sent reports whether Gmail filed the mail as sent by the account itself.
func (s *session) Sent(uid uint32) (bool, error) {
	reply, err := s.command(fmt.Sprintf("UID FETCH %d (X-GM-LABELS)", uid))
	if err != nil {
		return false, fmt.Errorf("read the labels of a mail: %w", err)
	}
	return strings.Contains(strings.Join(reply.lines, " "), `"\\Sent"`), nil
}

func (s *session) command(text string) (response, error) {
	s.tag++
	tag := "a" + strconv.Itoa(s.tag)
	if _, err := io.WriteString(s.conn, tag+" "+text+"\r\n"); err != nil {
		return response{}, err
	}
	var reply response
	size := 0
	for {
		line, err := s.line()
		if err != nil {
			return response{}, err
		}
		if status, ok := strings.CutPrefix(line, tag+" "); ok {
			if !strings.HasPrefix(strings.ToUpper(status), "OK") {
				return response{}, errRefused
			}
			return reply, nil
		}
		for match := literalMark.FindStringSubmatch(line); match != nil; match = literalMark.FindStringSubmatch(line) {
			n, err := strconv.Atoi(match[1])
			if err != nil || n > maxLiteral {
				return response{}, errors.New("the mail server sent too much data")
			}
			literal := make([]byte, n)
			if _, err := io.ReadFull(s.reader, literal); err != nil {
				return response{}, err
			}
			reply.literals = append(reply.literals, literal)
			size += n
			rest, err := s.line()
			if err != nil {
				return response{}, err
			}
			line = strings.TrimSuffix(line, match[0]) + rest
		}
		if size += len(line); size > maxResponse {
			return response{}, errors.New("the mail server sent too much data")
		}
		reply.lines = append(reply.lines, line)
	}
}

func (s *session) line() (string, error) {
	line, err := s.reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.New("the mail server sent too much data")
	}
	return strings.TrimRight(string(line), "\r\n"), err
}

func (r response) number(pattern *regexp.Regexp) uint32 {
	for _, line := range r.lines {
		if match := pattern.FindStringSubmatch(line); match != nil {
			n, _ := strconv.ParseUint(match[1], 10, 32)
			return uint32(n)
		}
	}
	return 0
}

// quote writes a quoted string. Callers check that the text is printable
// ASCII, so it cannot end the command.
func quote(text string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + `"`
}
