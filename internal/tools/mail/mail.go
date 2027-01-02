// Package mail sends the mails of the agents, only to the people that the
// configuration allows.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxMails is how many mails a step may send with a tool.
const maxMails = 10

// ErrSignIn reports that the server refused the address and its password.
var ErrSignIn = errors.New("the mail server does not accept the address and the password")

// Dialer connects to a mail server.
type Dialer func(ctx context.Context, address string) (net.Conn, error)

// Runner sends mails. It lives as long as a step.
type Runner struct {
	Secrets process.Secrets
	// Dial replaces the network in tests, where nothing encrypts.
	Dial Dialer

	mu   sync.Mutex
	sent map[string]int
}

// Run sends one mail.
func (r *Runner) Run(ctx context.Context, task string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	var in struct {
		To      []string `json:"to"`
		Subject string   `json:"subject"`
		Body    string   `json:"body"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, false, err
	}
	to, err := allowed(in.To, def.Recipients)
	if err != nil {
		return refusal(err)
	}
	if strings.ContainsAny(in.Subject, "\r\n") {
		return refusal(errors.New("the subject must be one line"))
	}
	key := task + "\x00" + def.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sent[key] >= maxMails {
		return refusal(fmt.Errorf("this step already sent %d mails, which is the limit", maxMails))
	}
	message, err := compose(def.Address, to, in.Subject, in.Body)
	if err != nil {
		return nil, false, err
	}
	client, err := r.open(ctx, def)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = client.Close() }()
	if err := deliver(client, def.Address, to, message); err != nil {
		return nil, false, err
	}
	if r.sent == nil {
		r.sent = make(map[string]int)
	}
	r.sent[key]++
	out, err := json.Marshal(map[string]any{"sent": true, "to": to})
	return out, false, err
}

// refusal tells the agent what to correct, which a failure of the tool does not.
func refusal(err error) ([]byte, bool, error) {
	out, _ := json.Marshal(map[string]any{"sent": false, "error": err.Error()})
	return out, false, nil
}

// Close implements tools.Runner.
func (*Runner) Close(string) {}

// Destination implements tools.Addresser with the recipients.
func (*Runner) Destination(ctx context.Context, _ workflows.Tool, input json.RawMessage) (context.Context, string) {
	var in struct {
		To []string `json:"to"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ctx, ""
	}
	return ctx, strings.Join(in.To, ", ")
}

// Check signs in to the server and sends nothing.
func (r *Runner) Check(ctx context.Context, def workflows.Tool) error {
	client, err := r.open(ctx, def)
	if err != nil {
		return err
	}
	return client.Close()
}

// allowed returns the plain addresses of to, or the first that nobody allowed.
func allowed(to, recipients []string) ([]string, error) {
	if len(to) == 0 {
		return nil, errors.New("the mail has no recipient")
	}
	var plain []string
	for _, text := range to {
		address, err := mail.ParseAddress(text)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address", text)
		}
		_, domain, _ := strings.Cut(address.Address, "@")
		if !slices.ContainsFunc(recipients, func(r string) bool {
			return strings.EqualFold(r, address.Address) || strings.EqualFold(r, "@"+domain)
		}) {
			return nil, fmt.Errorf("%s is not among the recipients that the configuration allows: %s", address.Address, strings.Join(recipients, ", "))
		}
		plain = append(plain, address.Address)
	}
	return plain, nil
}

func compose(from string, to []string, subject, body string) ([]byte, error) {
	var b bytes.Buffer
	_, domain, _ := strings.Cut(from, "@")
	for _, header := range [][2]string{
		{"From", from}, {"To", strings.Join(to, ", ")}, {"Subject", mime.QEncoding.Encode("utf-8", subject)},
		{"Date", time.Now().Format(time.RFC1123Z)}, {"Message-ID", "<" + rand.Text() + "@" + domain + ">"},
		{"MIME-Version", "1.0"}, {"Content-Type", "text/plain; charset=utf-8"}, {"Content-Transfer-Encoding", "quoted-printable"},
		// Answering machines leave it alone.
		{"Auto-Submitted", "auto-generated"},
	} {
		b.WriteString(header[0] + ": " + header[1] + "\r\n")
	}
	b.WriteString("\r\n")
	w := quotedprintable.NewWriter(&b)
	if _, err := w.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// deliver hands the mail over. Once its text is on the way, only an answer of
// the server says that it did not take it.
func deliver(client *smtp.Client, from string, to []string, message []byte) error {
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, address := range to {
		if err := client.Rcpt(address); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(message); err == nil {
		err = w.Close()
	}
	if _, answered := errors.AsType[*textproto.Error](err); err != nil && !answered {
		return fmt.Errorf("%w: the connection to the mail server broke: %w", tools.ErrUncertain, err)
	}
	if err != nil {
		return err
	}
	// The mail is on its way, whatever the goodbye says.
	_ = client.Quit()
	return nil
}

// open connects and signs in. The password only travels encrypted: from the
// start at port 465, and after STARTTLS at any other.
func (r *Runner) open(ctx context.Context, def workflows.Tool) (_ *smtp.Client, err error) {
	password, err := process.ResolveRef(def.Credential, r.Secrets)
	if err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(def.Server)
	if err != nil {
		return nil, err
	}
	settings := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	dial := r.Dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			if port == "465" {
				return (&tls.Dialer{Config: settings}).DialContext(ctx, "tcp", address)
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}
	}
	conn, err := dial(ctx, def.Server)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", def.Server, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("greet %s: %w", def.Server, err)
	}
	defer func() {
		if err != nil {
			_ = client.Close()
		}
	}()
	if port != "465" && r.Dial == nil {
		if err = client.StartTLS(settings); err != nil {
			return nil, fmt.Errorf("encrypt the connection to %s: %w", def.Server, err)
		}
	}
	if err = client.Auth(smtp.PlainAuth("", def.Address, password, host)); err != nil {
		return nil, ErrSignIn
	}
	return client, nil
}
