package triggers

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/imaptest"
)

const verified = "Authentication-Results: mx.example.net; dkim=pass header.d=example.com; dmarc=pass header.from=example.com\n"

func newMailbox(t *testing.T, config MailConfig) (*Mail, *imaptest.Server) {
	t.Helper()
	m, err := NewMail(config)
	if err != nil {
		t.Fatal(err)
	}
	server := imaptest.New()
	return m.WithDialer(server.Dial).WithPassword(imaptest.Password), server
}

func exampleMailbox(t *testing.T) (*Mail, *imaptest.Server) {
	return newMailbox(t, MailConfig{Address: "bot@example.net", Server: "imap.example.net", Verifier: "mx.example.net", From: []string{"Ana@example.com"}})
}

func poll(t *testing.T, m *Mail, cursor string) Poll {
	t.Helper()
	result, err := m.Poll(t.Context(), cursor, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMailPollStopsWithItsContext(t *testing.T) {
	m, _ := exampleMailbox(t)
	client, silent := net.Pipe()
	t.Cleanup(func() { _ = silent.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	m = m.WithDialer(func(context.Context, string) (net.Conn, error) {
		time.AfterFunc(10*time.Millisecond, cancel)
		return client, nil
	})
	start := time.Now()
	if _, err := m.Poll(ctx, "7-1", time.Time{}); err == nil {
		t.Fatal("a silent server gave an answer")
	}
	if waited := time.Since(start); waited > mailTimeout/2 {
		t.Fatalf("the poll ended after %s, want it to end with its context", waited)
	}
}

func TestMailPoll(t *testing.T) {
	m, server := exampleMailbox(t)
	server.Deliver(verified + "From: ana@example.com\nSubject: old\n\nbefore the trigger")
	start := poll(t, m, "2026-12-23T12:00:00Z").Cursor
	if start != "7-1" || poll(t, m, start).Item.Key != "" {
		t.Fatalf("first cursor = %q", start)
	}

	server.Deliver(verified + "From: eve@example.com\nSubject: not allowed\n\nx")
	server.Deliver(verified + "From: Ana <ANA@example.com>\nSubject: =?utf-8?q?Informe_de_a=C3=B1o?=\nDate: Wed, 23 Dec 2026 09:00:00 -0300\n\nHola\nchau\n")
	server.Deliver(verified + "From: ana@example.com\nSubject: later\n\nsecond")
	result := poll(t, m, start)
	want := map[string]any{"subject": "Informe de año", "body": "Hola\nchau", "from": "ana@example.com", "date": "2026-12-23T12:00:00Z"}
	if result.Item.Key != "7-3" {
		t.Fatalf("item = %+v", result)
	}
	for name, value := range want {
		if result.Item.Fields[name] != value {
			t.Errorf("%s = %q, want %q", name, result.Item.Fields[name], value)
		}
	}
	if again, err := m.Resolve(t.Context(), "7-3", start); err != nil || again.Fields["body"] != "Hola\nchau" {
		t.Fatalf("resolve = %+v, %v", again, err)
	}
	if next := poll(t, m, "7-3"); next.Item.Key != "7-4" {
		t.Fatalf("next = %+v", next)
	}
	for _, command := range server.Commands() {
		if !strings.HasPrefix(command, "LOGIN") && !strings.HasPrefix(command, "EXAMINE") && !strings.HasPrefix(command, "UID SEARCH") && !strings.Contains(command, "PEEK") {
			t.Errorf("the trigger sent %q", command)
		}
	}

	server.Renumber()
	if _, err := m.Resolve(t.Context(), "7-4", ""); err == nil {
		t.Errorf("resolve in a renumbered folder = %v", err)
	}
	if got := poll(t, m, "7-4").Cursor; got != "8-0" {
		t.Errorf("cursor of a renumbered folder = %q", got)
	}
}

func TestMailPassesOverALotOfForeignMail(t *testing.T) {
	m, server := exampleMailbox(t)
	for range maxMailPerPoll + 5 {
		server.Deliver("From: eve@example.com\n\nx")
	}
	if got := poll(t, m, "7-0").Cursor; got != "7-50" {
		t.Fatalf("cursor = %q", got)
	}
	if got := poll(t, m, "7-50").Cursor; got != "7-55" {
		t.Fatalf("cursor = %q", got)
	}
}

func TestMailBelievesOnlyVerifiedSenders(t *testing.T) {
	const from = "From: ana@example.com\n"
	for name, tt := range map[string]struct {
		header string
		want   string // "", "refused" or "started"
	}{
		"dmarc":                {"Authentication-Results: mx.example.net; dmarc=pass (p=NONE sp=NONE) header.from=example.com\n" + from, "started"},
		"dkim of the domain":   {"Authentication-Results: mx.example.net 1;\n dkim=pass header.i=@example.com header.s=a header.b=\"ab+/c=\"\n" + from, "started"},
		"no check":             {from, "refused"},
		"failed":               {"Authentication-Results: mx.example.net; dmarc=fail header.from=example.com\n" + from, "refused"},
		"dkim of another":      {"Authentication-Results: mx.example.net; dkim=pass header.d=evil.com; dmarc=none header.from=example.com\n" + from, "refused"},
		"only spf":             {"Authentication-Results: mx.example.net; spf=pass smtp.mailfrom=example.com\n" + from, "refused"},
		"another server":       {"Authentication-Results: mx.evil.com; dmarc=pass header.from=example.com\n" + from, "refused"},
		"forged below":         {"Authentication-Results: mx.example.net; dmarc=fail header.from=example.com\nAuthentication-Results: mx.example.net; dmarc=pass header.from=example.com\n" + from, "refused"},
		"result in a comment":  {"Authentication-Results: mx.example.net; spf=pass (domain of a; dmarc=pass header.from=example.com) smtp.mailfrom=a\n" + from, "refused"},
		"result in a quote":    {"Authentication-Results: mx.example.net; spf=pass smtp.mailfrom=\"x; dmarc=pass header.from=example.com \"@evil.com\n" + from, "refused"},
		"quote ends a comment": {"Authentication-Results: mx.example.net; spf=pass (domain of \"x) ; dmarc=pass header.from=example.com (\"@evil.com is fine)\n" + from, "refused"},
		"two senders":          {verified + "From: ana@example.com, eve@example.com\n", ""},
		"two From headers":     {verified + from + "From: eve@example.com\n", ""},
		"allowed as a name":    {verified + "From: \"ana@example.com\" <eve@example.com>\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			m, server := exampleMailbox(t)
			server.Deliver(tt.header + "Subject: hi\n\nbody")
			item := poll(t, m, "7-0").Item
			got := ""
			if item.Key != "" {
				got = "started"
			}
			if item.Refused != "" {
				got = "refused"
				if item.Fields != nil {
					t.Errorf("a refused mail shows its text: %v", item.Fields)
				}
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGmailBelievesWhatTheAccountSends(t *testing.T) {
	m, server := newMailbox(t, MailConfig{Address: "me@gmail.com", From: []string{"me@gmail.com", "ana@example.com"}})
	server.DeliverSent("From: me@gmail.com\nSubject: note\n\nto myself")
	server.Deliver("From: me@gmail.com\nSubject: forged\n\nx")
	server.DeliverSent("From: ana@example.com\nSubject: other\n\nx")
	if item := poll(t, m, "7-0").Item; item.Key != "7-1" || item.Refused != "" || item.Fields["body"] != "to myself" {
		t.Fatalf("own mail = %+v", item)
	}
	for _, cursor := range []string{"7-1", "7-2"} {
		if item := poll(t, m, cursor).Item; item.Refused == "" {
			t.Errorf("mail after %s started a task: %+v", cursor, item)
		}
	}
}

// Only Gmail says which mail the account sent, so nobody else is asked.
func TestOwnMailNeedsVerificationElsewhere(t *testing.T) {
	m, server := newMailbox(t, MailConfig{Address: "me@icloud.com", From: []string{"me@icloud.com"}})
	server.DeliverSent("From: me@icloud.com\nSubject: x\n\nx")
	if item := poll(t, m, "7-0").Item; item.Refused == "" {
		t.Fatalf("unverified mail started a task: %+v", item)
	}
}

func TestMailText(t *testing.T) {
	big := strings.Repeat("línea larga\n", 40000)
	for name, tt := range map[string]struct{ mail, want string }{
		"plain":        {"\nHello\n", "Hello"},
		"alternatives": {"Content-Type: multipart/alternative; boundary=b\n\n--b\nContent-Type: text/html\n\n<p>no</p>\n--b\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: quoted-printable\n\na=C3=B1o =\nnuevo\n--b--\n", "año nuevo"},
		"nested":       {"Content-Type: multipart/mixed; boundary=a\n\n--a\nContent-Type: multipart/alternative; boundary=b\n\n--b\nContent-Type: text/plain\nContent-Transfer-Encoding: base64\n\nSG9s\nYQ==\n--b--\n--a--\n", "Hola"},
		"attachment":   {"Content-Type: multipart/mixed; boundary=a\n\n--a\nContent-Type: text/plain\nContent-Disposition: attachment; filename=x.txt\n\nsecret\n--a\nContent-Type: text/plain\n\nbody\n--a--\n", "body"},
		"latin1":       {"Content-Type: text/plain; charset=ISO-8859-1\nContent-Transfer-Encoding: quoted-printable\n\na=F1o\n", "año"},
		"only html":    {"Content-Type: text/html\n\n<p>x</p>\n", "x"},
		"blank plain":  {"Content-Type: multipart/alternative; boundary=b\n\n--b\nContent-Type: text/plain\n\n \n--b\nContent-Type: text/html; charset=windows-1252\nContent-Transfer-Encoding: quoted-printable\n\n<p>Total: 1.500 =80</p>\n--b--\n", "Total: 1.500 €"},
		"html file":    {"Content-Type: multipart/mixed; boundary=a\n\n--a\nContent-Type: text/html\nContent-Disposition: attachment\n\nsecret\n--a--\n", ""},
		"no charset":   {"Content-Type: text/plain; charset=x-odd\nContent-Transfer-Encoding: quoted-printable\n\nx =F1\n", "x �"},
		"windows-1252": {"Content-Type: text/plain; charset=windows-1252\nContent-Transfer-Encoding: quoted-printable\n\n=9320 =80=94 =96 a=F1o\n", "“20 €” – año"},
		"latin9":       {"Content-Type: text/plain; charset=ISO-8859-15\nContent-Transfer-Encoding: quoted-printable\n\n20 =A4\n", "20 €"},
		"control":      {"\na\x1b[31mb\x00c\n", "a[31mbc"},
		"cut":          {"Content-Type: multipart/mixed; boundary=a\n\n--a\nContent-Type: text/plain; charset=utf-8\n\n" + big + "--a--\n", Trunc(maxMailBody, strings.TrimSpace(big))},
	} {
		t.Run(name, func(t *testing.T) {
			m, server := exampleMailbox(t)
			server.Deliver(verified + "From: ana@example.com\nSubject: hi\n" + tt.mail)
			if got := poll(t, m, "7-0").Item.Fields["body"]; got != tt.want {
				t.Fatalf("body = %.80q, want %.80q", got, tt.want)
			}
		})
	}
}

func TestMailSignIn(t *testing.T) {
	m, server := exampleMailbox(t)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.WithPassword("secret one").Check(t.Context()); !errors.Is(err, ErrMailLogin) || strings.Contains(err.Error(), "secret") {
		t.Errorf("wrong password = %v", err)
	}
	if err := m.WithPassword("").Check(t.Context()); !errors.Is(err, ErrMailPassword) {
		t.Errorf("no password = %v", err)
	}
	before := len(server.Commands())
	if err := m.WithPassword("x\"\r\na9 DELETE INBOX").Check(t.Context()); !errors.Is(err, ErrMailLogin) || len(server.Commands()) != before {
		t.Errorf("a password with line ends reached the server: %v", err)
	}
	gmail, _ := newMailbox(t, MailConfig{Address: "me@gmail.com", From: []string{"me@gmail.com"}})
	if err := gmail.WithPassword("app pass word").Check(t.Context()); err != nil {
		t.Errorf("app password in groups = %v", err)
	}
}

// The default connection is encrypted and checks who answers.
func TestMailNeedsTLS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("* OK ready\r\n"))
		data := make([]byte, 1024)
		n, _ := conn.Read(data)
		received <- string(data[:n])
	}()
	m, err := NewMail(MailConfig{Address: "bot@example.net", Server: listener.Addr().String(), Verifier: "mx", From: []string{"a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.WithPassword("hunter2").Check(t.Context()); err == nil {
		t.Fatal("signed in without TLS")
	}
	if got := <-received; strings.Contains(got, "hunter2") {
		t.Fatal("the password went out in the clear")
	}
}

func TestNewMail(t *testing.T) {
	good := MailConfig{Address: "me@gmail.com", From: []string{"me@gmail.com"}}
	for name, tt := range map[string]struct {
		change func(*MailConfig)
		want   string
	}{
		"gmail":            {func(*MailConfig) {}, ""},
		"icloud":           {func(c *MailConfig) { c.Address = "me@icloud.com" }, ""},
		"no address":       {func(c *MailConfig) { c.Address = "" }, "address:"},
		"name and address": {func(c *MailConfig) { c.Address = "Me <me@gmail.com>" }, "address:"},
		"no senders":       {func(c *MailConfig) { c.From = nil }, "allowed senders"},
		"whole domain":     {func(c *MailConfig) { c.From = []string{"@gmail.com"} }, "from:"},
		"unknown server":   {func(c *MailConfig) { c.Address = "me@example.com" }, "server must name"},
		"no verifier":      {func(c *MailConfig) { c.Server = "imap.example.com" }, "verifier must be"},
		"bad host":         {func(c *MailConfig) { c.Server = "a b" }, "host name"},
		"bad port":         {func(c *MailConfig) { c.Server = "a:0" }, "invalid port"},
		"folder":           {func(c *MailConfig) { c.Folder = "a\r\nb" }, "folder must have"},
	} {
		config := good
		tt.change(&config)
		_, err := NewMail(config)
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}
