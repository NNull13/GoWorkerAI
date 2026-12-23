// Package imaptest is a small IMAP server for tests of mail triggers.
package imaptest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Password is the one that the server accepts.
const Password = "app password"

// Server holds one folder, INBOX. It answers what a mail trigger asks and
// refuses any other command, so a write to the mailbox fails the test.
type Server struct {
	mu       sync.Mutex
	validity uint32
	mail     []stored
	down     bool
	commands []string
}

type stored struct {
	raw  string
	sent bool
}

// New returns an empty mailbox.
func New() *Server { return &Server{validity: 7} }

// Deliver adds a mail, with the lines ended as mail ends them. The first one
// has UID 1.
func (s *Server) Deliver(raw string) { s.add(raw, false) }

// DeliverSent adds a mail that Gmail files as sent by the account.
func (s *Server) DeliverSent(raw string) { s.add(raw, true) }

func (s *Server) add(raw string, sent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mail = append(s.mail, stored{strings.ReplaceAll(raw, "\n", "\r\n"), sent})
}

// Renumber empties the folder and changes its UIDVALIDITY.
func (s *Server) Renumber() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.validity++
	s.mail = nil
}

// SetDown makes the server refuse connections, or accept them again.
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// Commands returns what the server was asked so far, without the passwords.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Dial connects to the server. It is a triggers.MailDialer.
func (s *Server) Dial(context.Context, string) (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return nil, errors.New("connection refused")
	}
	client, server := net.Pipe()
	go s.serve(server)
	return client, nil
}

var (
	searchCommand = regexp.MustCompile(`^UID SEARCH UID (\d+):(\d+)$`)
	fetchCommand  = regexp.MustCompile(`^UID FETCH (\d+) \(BODY\.PEEK\[(HEADER)?\]<0\.(\d+)>\)$`)
	labelsCommand = regexp.MustCompile(`^UID FETCH (\d+) \(X-GM-LABELS\)$`)
)

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	fmt.Fprint(conn, "* OK ready\r\n")
	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		tag, command, _ := strings.Cut(lines.Text(), " ")
		fmt.Fprint(conn, withTag(s.answer(command), tag)+"\r\n")
	}
}

// answer returns the reply to a command, with "%s" where its tag goes.
func (s *Server) answer(command string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	number := func(text string) int { n, _ := strconv.Atoi(text); return n }
	if login, ok := strings.CutPrefix(command, "LOGIN "); ok {
		s.commands = append(s.commands, "LOGIN")
		if strings.HasSuffix(login, ` "`+Password+`"`) || strings.HasSuffix(login, ` "`+strings.ReplaceAll(Password, " ", "")+`"`) {
			return "%s OK signed in"
		}
		return "%s NO [AUTHENTICATIONFAILED] Invalid credentials"
	}
	s.commands = append(s.commands, command)
	if command == `EXAMINE "INBOX"` {
		return fmt.Sprintf("* %d EXISTS\r\n* OK [UIDVALIDITY %d] valid\r\n* OK [UIDNEXT %d] next\r\n", len(s.mail), s.validity, len(s.mail)+1) + "%s OK [READ-ONLY] opened"
	}
	if match := searchCommand.FindStringSubmatch(command); match != nil {
		var found strings.Builder
		found.WriteString("* SEARCH")
		for uid := number(match[1]); uid <= min(number(match[2]), len(s.mail)); uid++ {
			found.WriteString(" " + strconv.Itoa(uid))
		}
		return found.String() + "\r\n%s OK done"
	}
	if match := fetchCommand.FindStringSubmatch(command); match != nil {
		uid := number(match[1])
		if uid > len(s.mail) {
			return "%s OK nothing"
		}
		text := s.mail[uid-1].raw
		if match[2] != "" {
			head, _, _ := strings.Cut(text, "\r\n\r\n")
			text = head + "\r\n\r\n"
		}
		text = text[:min(len(text), number(match[3]))]
		return fmt.Sprintf("* %d FETCH (UID %d BODY[%s]<0> {%d}\r\n%s)\r\n", uid, uid, match[2], len(text), text) + "%s OK done"
	}
	if match := labelsCommand.FindStringSubmatch(command); match != nil {
		labels := `"\\Important"`
		if uid := number(match[1]); uid <= len(s.mail) && s.mail[uid-1].sent {
			labels += ` "\\Sent"`
		}
		return fmt.Sprintf("* %s FETCH (X-GM-LABELS (%s) UID %s)\r\n", match[1], labels, match[1]) + "%s OK done"
	}
	return "%s BAD unknown command"
}

// withTag fills in the tag of the last line. A mail can contain "%s" too.
func withTag(reply, tag string) string {
	i := strings.LastIndex(reply, "%s")
	return reply[:i] + tag + reply[i+len("%s"):]
}
