package webhook

import (
	"errors"
	"net"
	"testing"
)

// callers is a listener with the connections of the given senders.
type callers struct {
	net.Listener
	from []string
	open map[string]bool
}

type caller struct {
	net.Conn
	c    *callers
	from string
}

func (c *callers) Accept() (net.Conn, error) {
	if len(c.from) == 0 {
		return nil, errors.New("no more")
	}
	from := c.from[0]
	c.from, c.open[from] = c.from[1:], true
	return caller{c: c, from: from}, nil
}

func (c caller) RemoteAddr() net.Addr {
	address, _ := net.ResolveTCPAddr("tcp", c.from)
	return address
}

func (c caller) Close() error {
	delete(c.c.open, c.from)
	return nil
}

func TestGateLetsInOnlyPrivateNetworks(t *testing.T) {
	t.Parallel()
	for from, want := range map[string]bool{
		"127.0.0.1:1": true, "[::1]:1": true, "10.1.2.3:1": true, "172.16.0.9:1": true, "192.168.1.7:1": true, "[fd00::1]:1": true, "[fd7a:115c:a1e0::1]:1": true, "[::ffff:192.168.1.7]:1": true, "169.254.1.1:1": true,
		"8.8.8.8:1": false, "172.32.0.1:1": false, "100.64.0.1:1": false, "[2001:db8::1]:1": false, "[::ffff:8.8.8.8]:1": false,
	} {
		c := &callers{from: []string{from}, open: map[string]bool{}}
		conn, err := newGate(c, 1).Accept()
		if (err == nil) != want || c.open[from] != want {
			t.Errorf("%s: %v, %v, open %t, want let in %t", from, conn, err, c.open[from], want)
		}
	}
}

func TestGateHasAFewPlaces(t *testing.T) {
	t.Parallel()
	c := &callers{from: []string{"10.0.0.1:1", "10.0.0.2:1", "10.0.0.3:1"}, open: map[string]bool{}}
	g := newGate(c, 1)
	first, err := g.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(); err == nil || len(c.open) != 1 {
		t.Fatalf("open = %v, %v, want only the first", c.open, err)
	}
	// Closing twice frees one place.
	_, _ = first.Close(), first.Close()
	c.from = []string{"10.0.0.4:1", "10.0.0.5:1"}
	if _, err := g.Accept(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(); err == nil {
		t.Fatal("two places after one was freed")
	}
}
