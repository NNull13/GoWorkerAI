package webhook

import (
	"net"
	"net/netip"
	"sync"
)

// gate lets in the senders of private networks only, a few at a time. It drops
// any other before it can say a word, also when a router sends the port here.
type gate struct {
	net.Listener
	places chan struct{}
}

func newGate(listener net.Listener, places int) *gate {
	return &gate{Listener: listener, places: make(chan struct{}, places)}
}

func (g *gate) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if !nearby(conn.RemoteAddr()) {
			_ = conn.Close()
			continue
		}
		select {
		case g.places <- struct{}{}:
			return &guest{Conn: conn, leave: sync.OnceFunc(func() { <-g.places })}, nil
		default:
			_ = conn.Close()
		}
	}
}

func nearby(address net.Addr) bool {
	sender, err := netip.ParseAddrPort(address.String())
	if err != nil {
		return false
	}
	ip := sender.Addr()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

type guest struct {
	net.Conn
	leave func()
}

func (g *guest) Close() error {
	defer g.leave()
	return g.Conn.Close()
}
