package mail

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// outbox is a mail server that keeps what it gets.
type outbox struct {
	mails []string
	to    []string
	// cut is the command that it leaves without an answer, or "text" for the
	// text of the mail. refuses says that it does not take the text.
	cut     string
	refuses bool
}

func (o *outbox) dial(context.Context, string) (net.Conn, error) {
	ours, theirs := net.Pipe()
	go o.serve(theirs)
	return ours, nil
}

func (o *outbox) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	say := func(text string) { _, _ = io.WriteString(conn, text+"\r\n") }
	say("220 localhost")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		verb, rest, _ := strings.Cut(line, " ")
		if verb == o.cut {
			return
		}
		switch verb {
		case "EHLO":
			say("250-localhost\r\n250 AUTH PLAIN")
		case "AUTH":
			data, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(rest, "PLAIN "))
			if string(data) != "\x00team@example.com\x00good" {
				say("535 no")
				continue
			}
			say("235 ok")
		case "RCPT":
			o.to = append(o.to, rest)
			say("250 ok")
		case "DATA":
			say("354 go")
			var text strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil || line == ".\r\n" {
					break
				}
				text.WriteString(line)
			}
			if o.cut == "text" {
				return
			}
			if o.refuses {
				say("554 no")
				continue
			}
			o.mails = append(o.mails, text.String())
			say("250 ok")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func setup() (*outbox, *Runner, workflows.Tool) {
	o := &outbox{}
	secrets := func(name string) (string, error) { return name, nil }
	return o, &Runner{Dial: o.dial, Secrets: secrets}, workflows.Tool{
		Name: "mail", Kind: "mail", Address: "team@example.com", Server: "localhost:587", Credential: "secret:good",
		Recipients: []string{"boss@example.com", "@friends.org"},
	}
}

func TestSendsAMail(t *testing.T) {
	o, r, def := setup()
	out, _, err := r.Run(t.Context(), "t_1", def, "", json.RawMessage(`{"to":["Boss@example.com","ana@friends.org"],"subject":"Informe diario ñ","body":"Hola\n.\nTodo está bien"}`))
	if err != nil || !strings.Contains(string(out), `"sent":true`) {
		t.Fatalf("run = %s, %v", out, err)
	}
	if len(o.mails) != 1 || len(o.to) != 2 {
		t.Fatalf("mails = %q to %q", o.mails, o.to)
	}
	for _, want := range []string{"From: team@example.com\r\n", "To: Boss@example.com, ana@friends.org\r\n", "Subject: =?utf-8?q?", "\r\n\r\nHola\r\n", "Todo est=C3=A1 bien"} {
		if !strings.Contains(o.mails[0], want) {
			t.Errorf("no %q in %q", want, o.mails[0])
		}
	}
}

func TestRefusesAMail(t *testing.T) {
	for name, input := range map[string]string{
		"not among the recipients": `{"to":["boss@example.com","eve@evil.com"],"subject":"x","body":"y"}`,
		"no recipient":             `{"to":[],"subject":"x","body":"y"}`,
		"not an address":           `{"to":["boss"],"subject":"x","body":"y"}`,
		"must be one line":         `{"to":["boss@example.com"],"subject":"x\r\nBcc: eve@evil.com","body":"y"}`,
	} {
		o, r, def := setup()
		out, _, err := r.Run(t.Context(), "t_1", def, "", json.RawMessage(input))
		if err != nil || !strings.Contains(string(out), name) || len(o.mails) != 0 {
			t.Errorf("%s: %s, %v, %d mails", name, out, err, len(o.mails))
		}
	}
}

func TestLimitsTheMailsOfAStep(t *testing.T) {
	o, r, def := setup()
	input := json.RawMessage(`{"to":["boss@example.com"],"subject":"x","body":"y"}`)
	var out []byte
	for range maxMails + 1 {
		var err error
		if out, _, err = r.Run(t.Context(), "t_1", def, "", input); err != nil {
			t.Fatal(err)
		}
	}
	if len(o.mails) != maxMails || !strings.Contains(string(out), "limit") {
		t.Errorf("%d mails, last answer %s", len(o.mails), out)
	}
}

func TestCheckSignsIn(t *testing.T) {
	o, r, def := setup()
	if err := r.Check(t.Context(), def); err != nil || len(o.mails) != 0 {
		t.Errorf("check = %v, %d mails", err, len(o.mails))
	}
	def.Credential = "secret:bad"
	if err := r.Check(t.Context(), def); !errors.Is(err, ErrSignIn) {
		t.Errorf("wrong password: %v", err)
	}
}

// Once the text is on its way, only the server can say that it did not take it.
func TestSaysWhenTheMailMayHaveLeft(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, cut string
		refuses   bool
		want      bool
	}{
		{name: "cut before the recipient", cut: "RCPT"},
		{name: "cut before the text", cut: "DATA"},
		{name: "text refused", refuses: true},
		{name: "cut after the text", cut: "text", want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o, r, def := setup()
			o.cut, o.refuses = tt.cut, tt.refuses
			_, _, err := r.Run(t.Context(), "t_1", def, "", json.RawMessage(`{"to":["boss@example.com"],"subject":"x","body":"y"}`))
			if err == nil || errors.Is(err, tools.ErrUncertain) != tt.want {
				t.Errorf("error = %v, want uncertain %t", err, tt.want)
			}
		})
	}
}

func TestDestination(t *testing.T) {
	t.Parallel()
	_, runner, def := setup()
	if _, got := runner.Destination(t.Context(), def, json.RawMessage(`{"to":["ana@example.com","leo@example.com"],"subject":"Out"}`)); got != "ana@example.com, leo@example.com" {
		t.Errorf("destination = %q", got)
	}
}
