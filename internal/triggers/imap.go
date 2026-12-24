package triggers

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
	"time"
)

const (
	mailTimeout     = 20 * time.Second
	maxIMAPLine     = 64 << 10
	maxIMAPLiteral  = 512 << 10
	maxIMAPResponse = 1 << 20
)

// ErrMailLogin reports that the mail server refused the address or password.
// It never carries the words of the server.
var ErrMailLogin = errors.New("the mail server refused the address or the password; providers such as Gmail need an app password")

var (
	imapLiteral  = regexp.MustCompile(`\{(\d+)\}$`)
	imapValidity = regexp.MustCompile(`\[UIDVALIDITY (\d+)\]`)
	imapNext     = regexp.MustCompile(`\[UIDNEXT (\d+)\]`)
)

// MailDialer opens an encrypted connection to a mail server.
type MailDialer func(ctx context.Context, address string) (net.Conn, error)

func dialMail(ctx context.Context, address string) (net.Conn, error) {
	return (&tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", address)
}

// imapSession speaks the few commands that reading a folder needs. None of
// them changes the mailbox.
type imapSession struct {
	conn net.Conn
	// release stops the cancellation of the context from closing conn.
	release func() bool
	reader  *bufio.Reader
	tag     int
}

// imapReply holds the lines before the final one, and the literals in them.
type imapReply struct {
	lines    []string
	literals [][]byte
}

// openIMAP connects, signs in and opens a folder for reading only. It returns
// the UIDVALIDITY of the folder and the UID that its next mail will get.
func openIMAP(ctx context.Context, dial MailDialer, server, user, password, folder string) (s *imapSession, validity, next uint32, err error) {
	conn, err := dial(ctx, server)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("connect to %s: %w", server, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	opened := &imapSession{conn: conn, reader: bufio.NewReaderSize(conn, maxIMAPLine)}
	// A read knows the deadline of the context but not its cancellation, and a
	// silent server must not keep the daemon from stopping.
	opened.release = context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			_ = conn.Close()
		}
	})
	defer func() {
		if err != nil {
			opened.close()
		}
	}()
	greeting, err := opened.line()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("read the greeting of %s: %w", server, err)
	}
	if !strings.HasPrefix(greeting, "* OK") {
		return nil, 0, 0, fmt.Errorf("%s does not accept sign-in", server)
	}
	if _, err = opened.command("LOGIN " + quoteIMAP(user) + " " + quoteIMAP(password)); err != nil {
		if errors.Is(err, errIMAPRefused) {
			err = ErrMailLogin
		}
		return nil, 0, 0, err
	}
	reply, err := opened.command("EXAMINE " + quoteIMAP(folder))
	if errors.Is(err, errIMAPRefused) {
		return nil, 0, 0, fmt.Errorf("the mailbox has no folder %q", folder)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	validity, next = reply.number(imapValidity), reply.number(imapNext)
	if validity == 0 || next == 0 {
		return nil, 0, 0, errors.New("the mail server does not number its mail")
	}
	return opened, validity, next, nil
}

// close ends the session. The mailbox is read-only, so nothing can be lost.
func (s *imapSession) close() {
	s.release()
	_ = s.conn.Close()
}

// between lists the UIDs of the mail numbered from first to last.
func (s *imapSession) between(first, last uint32) ([]uint32, error) {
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

// fetch reads up to limit bytes of a part of a mail without marking it as
// read. It returns nil for a mail that is gone.
func (s *imapSession) fetch(uid uint32, part string, limit int) ([]byte, error) {
	reply, err := s.command(fmt.Sprintf("UID FETCH %d (BODY.PEEK[%s]<0.%d>)", uid, part, limit))
	if err != nil {
		return nil, fmt.Errorf("read a mail: %w", err)
	}
	if len(reply.literals) == 0 {
		return nil, nil
	}
	return reply.literals[0], nil
}

// sent reports whether Gmail filed the mail as sent by the account itself.
func (s *imapSession) sent(uid uint32) (bool, error) {
	reply, err := s.command(fmt.Sprintf("UID FETCH %d (X-GM-LABELS)", uid))
	if err != nil {
		return false, fmt.Errorf("read the labels of a mail: %w", err)
	}
	return strings.Contains(strings.Join(reply.lines, " "), `"\\Sent"`), nil
}

var errIMAPRefused = errors.New("the mail server refused the request")

func (s *imapSession) command(text string) (imapReply, error) {
	s.tag++
	tag := "a" + strconv.Itoa(s.tag)
	if _, err := io.WriteString(s.conn, tag+" "+text+"\r\n"); err != nil {
		return imapReply{}, err
	}
	var reply imapReply
	size := 0
	for {
		line, err := s.line()
		if err != nil {
			return imapReply{}, err
		}
		if status, ok := strings.CutPrefix(line, tag+" "); ok {
			if !strings.HasPrefix(strings.ToUpper(status), "OK") {
				return imapReply{}, errIMAPRefused
			}
			return reply, nil
		}
		for match := imapLiteral.FindStringSubmatch(line); match != nil; match = imapLiteral.FindStringSubmatch(line) {
			n, err := strconv.Atoi(match[1])
			if err != nil || n > maxIMAPLiteral {
				return imapReply{}, errors.New("the mail server sent too much data")
			}
			literal := make([]byte, n)
			if _, err := io.ReadFull(s.reader, literal); err != nil {
				return imapReply{}, err
			}
			reply.literals = append(reply.literals, literal)
			size += n
			rest, err := s.line()
			if err != nil {
				return imapReply{}, err
			}
			line = strings.TrimSuffix(line, match[0]) + rest
		}
		if size += len(line); size > maxIMAPResponse {
			return imapReply{}, errors.New("the mail server sent too much data")
		}
		reply.lines = append(reply.lines, line)
	}
}

func (s *imapSession) line() (string, error) {
	line, err := s.reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.New("the mail server sent too much data")
	}
	return strings.TrimRight(string(line), "\r\n"), err
}

func (r imapReply) number(pattern *regexp.Regexp) uint32 {
	for _, line := range r.lines {
		if match := pattern.FindStringSubmatch(line); match != nil {
			n, _ := strconv.ParseUint(match[1], 10, 32)
			return uint32(n)
		}
	}
	return 0
}

// quoteIMAP writes a quoted string. Callers check that the text is printable
// ASCII, so it cannot end the command.
func quoteIMAP(text string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + `"`
}

func printableASCII(text string) bool {
	return text != "" && strings.IndexFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) < 0
}
