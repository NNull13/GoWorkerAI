package webhook

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const waitFor = 10 * time.Second

// freePort returns a port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no network: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// ownAddresses returns the addresses of this computer, other than its loopback,
// where a program of the same computer finds a server. Some networks, as those
// of a VPN, do not bring back what a computer sends to itself.
func ownAddresses(t *testing.T) []netip.Addr {
	t.Helper()
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Skipf("no network: %v", err)
	}
	probe := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: waitFor}
	go func() { _ = probe.Serve(listener) }()
	t.Cleanup(func() { _ = probe.Close() })
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	asker := &http.Client{Timeout: time.Second}
	var found []netip.Addr
	for _, address := range interfaces {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil || prefix.Addr().IsLoopback() {
			continue
		}
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+hostPort(prefix.Addr(), listener.Addr().(*net.TCPAddr).Port), http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := asker.Do(r)
		if err != nil {
			t.Logf("this computer does not find itself at %s: %v", address, err)
			continue
		}
		resp.Body.Close()
		found = append(found, prefix.Addr())
	}
	return found
}

func hostPort(address netip.Addr, port int) string {
	return netip.AddrPortFrom(address, uint16(port)).String()
}

// opens reports whether something listens at an address.
func opens(address netip.Addr, port int) bool {
	conn, err := net.DialTimeout("tcp", hostPort(address, port), time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// serve runs a server over the fixture until the test ends.
func (f *fixture) serve() *Server {
	f.t.Helper()
	s := NewServer(f.Hub, f.t.TempDir())
	s.handler.now = func() time.Time { return f.now }
	s.interval = 5 * time.Millisecond
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	f.t.Cleanup(func() {
		stop()
		<-done
	})
	return s
}

func await(t *testing.T, s *Server, what string, met func(client.Webhooks) bool) client.Webhooks {
	t.Helper()
	var status client.Webhooks
	for deadline := time.Now().Add(waitFor); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var err error
		if status, err = s.Status(t.Context()); err != nil {
			t.Fatal(err)
		}
		if met(status) {
			return status
		}
	}
	t.Fatalf("status = %+v, want %s", status, what)
	return status
}

func listening(status client.Webhooks) bool { return status.Listening }

func (f *fixture) post(c *http.Client, address string) (int, error) {
	f.t.Helper()
	r, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, address+"/hooks/inbox", strings.NewReader(`{"title":"x"}`))
	if err != nil {
		f.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+f.key)
	resp, err := c.Do(r)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, err
}

func TestServerFollowsTheConfiguration(t *testing.T) {
	f := newFixture(t, "", inboxTrigger)
	s := f.serve()
	first, second := freePort(t), freePort(t)
	sender := &http.Client{Timeout: waitFor}
	reach := func(port int) error {
		_, err := f.post(sender, fmt.Sprintf("http://127.0.0.1:%d", port))
		return err
	}
	if status := await(t, s, "off", func(client.Webhooks) bool { return true }); status.Listening || status.Reach != "" || len(status.Addresses) != 0 {
		t.Fatalf("status = %+v, want off by default", status)
	}

	f.publish(fmt.Sprintf(`{"reach":"computer","port":%d}`, first), inboxTrigger)
	status := await(t, s, "listening", listening)
	if want := fmt.Sprintf("http://127.0.0.1:%d", first); status.Addresses[0] != want || status.Triggers[0].Path != "/hooks/inbox" || !status.Triggers[0].HasKey {
		t.Fatalf("status = %+v, want %s", status, want)
	}
	if code, err := f.post(sender, status.Addresses[0]); err != nil || code != http.StatusAccepted {
		t.Fatalf("answer = %d, %v", code, err)
	}
	// Only this computer: no other interface has the port.
	for _, address := range ownAddresses(t) {
		if opens(address, first) {
			t.Fatalf("%s has the port open", address)
		}
	}

	// Senders that say nothing take the places, and the next one waits outside.
	takePlace := func() {
		t.Helper()
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", first))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	for range maxConnections {
		takePlace()
	}
	// The server frees the place of an earlier sender a moment after its answer,
	// so one of these may have found all of them taken and left one free.
	for deadline := time.Now().Add(waitFor); reach(first) == nil; takePlace() {
		if time.Now().After(deadline) {
			t.Fatal("no place was taken")
		}
	}

	f.publish(fmt.Sprintf(`{"reach":"computer","port":%d}`, second), inboxTrigger)
	await(t, s, "the other port", func(status client.Webhooks) bool { return status.Listening && status.Port == second })
	if reach(first) == nil || reach(second) != nil {
		t.Fatal("the port did not move")
	}
	f.publish("", inboxTrigger)
	for deadline := time.Now().Add(waitFor); reach(second) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the port stays open after turning webhooks off")
		}
	}
}

func TestServerOpensAgainAfterItsPortFails(t *testing.T) {
	f := newFixture(t, fmt.Sprintf(`{"reach":"computer","port":%d}`, freePort(t)), inboxTrigger)
	s := f.serve()
	await(t, s, "listening", listening)
	s.mu.Lock()
	server := s.open
	s.mu.Unlock()
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	s.lost(server)
	status := await(t, s, "listening again", listening)
	if code, err := f.post(&http.Client{Timeout: waitFor}, status.Addresses[0]); err != nil || code != http.StatusAccepted {
		t.Fatalf("answer = %d, %v", code, err)
	}
}

func TestServerSaysWhyItDoesNotListen(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no network: %v", err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	f := newFixture(t, fmt.Sprintf(`{"reach":"computer","port":%d}`, port), inboxTrigger)
	s := f.serve()
	status := await(t, s, "an error", func(status client.Webhooks) bool { return status.Error != "" })
	if status.Listening || !strings.Contains(status.Error, fmt.Sprintf("port %d cannot be opened", port)) {
		t.Fatalf("status = %+v", status)
	}
	busy.Close()
	if status = await(t, s, "listening once it is free", listening); status.Error != "" {
		t.Fatalf("error = %q after opening", status.Error)
	}
}

func TestServerEncryptsTheNetwork(t *testing.T) {
	port := freePort(t)
	f := newFixture(t, fmt.Sprintf(`{"reach":"network","port":%d}`, port), inboxTrigger)
	s := f.serve()
	status := await(t, s, "listening", listening)
	trusted := x509.NewCertPool()
	if !trusted.AppendCertsFromPEM([]byte(status.Certificate)) || strings.Contains(status.Certificate, "PRIVATE") {
		t.Fatalf("certificate = %q", status.Certificate)
	}
	sender := &http.Client{Timeout: waitFor, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trusted}}}
	accepts := func(address string) {
		t.Helper()
		if code, err := f.post(sender, address); err != nil || code != http.StatusAccepted {
			t.Errorf("%s = %d, %v", address, code, err)
		}
	}
	accepts(fmt.Sprintf("https://127.0.0.1:%d", port))
	accepts(fmt.Sprintf("https://localhost:%d", port))
	// The port is open to the network, and a private address is one of those listed.
	for _, address := range ownAddresses(t) {
		if !opens(address, port) {
			t.Errorf("%s does not have the port open", address)
		}
		listed := "https://" + hostPort(address, port)
		if slices.Contains(status.Addresses, listed) != address.IsPrivate() {
			t.Errorf("addresses = %q, with %s", status.Addresses, address)
		}
		if address.IsPrivate() {
			accepts(listed)
		}
	}
	// Whether this computer finds itself there or not, the certificate is valid at every address listed.
	for _, address := range status.Addresses {
		listed, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := s.ca.leaf(listed.Hostname(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: trusted, DNSName: listed.Hostname()}); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: waitFor}, "tcp", fmt.Sprintf("127.0.0.1:%d", port),
		&tls.Config{ServerName: "example.com", InsecureSkipVerify: true}) //nolint:gosec // the server has to refuse before anybody verifies
	if err == nil {
		_ = conn.Close()
		t.Error("the server has a certificate for a name that is not local")
	}
	if code, err := f.post(&http.Client{Timeout: waitFor}, fmt.Sprintf("https://127.0.0.1:%d", port)); err == nil {
		t.Errorf("a sender that does not trust the certificate got %d", code)
	}
	if code, err := f.post(&http.Client{Timeout: waitFor}, fmt.Sprintf("http://127.0.0.1:%d", port)); err == nil && code != http.StatusBadRequest {
		t.Errorf("a sender without encryption got %d", code)
	}
}
