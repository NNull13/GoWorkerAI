package imap_test

import (
	"net"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/imap"
)

// The default connection is encrypted and checks who answers.
func TestOpenerNeedsTLS(t *testing.T) {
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
	m, err := triggers.NewMail(triggers.MailConfig{Address: "bot@example.net", Server: listener.Addr().String(), Verifier: "mx", From: []string{"a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.WithOpener(imap.Opener(nil)).WithPassword("hunter2").Check(t.Context()); err == nil {
		t.Fatal("signed in without TLS")
	}
	if got := <-received; strings.Contains(got, "hunter2") {
		t.Fatal("the password went out in the clear")
	}
}
