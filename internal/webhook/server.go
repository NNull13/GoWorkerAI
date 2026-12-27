// Package webhook receives the requests that other programs send to the
// webhook triggers. It has its own port and its own handler with one route, so
// nothing else of the daemon can be reached through it.
package webhook

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// maxConnections bounds the senders that are served at the same time.
	maxConnections = 32
	// followInterval is how soon a published change opens or closes the port.
	followInterval = time.Second
	shutdownWait   = 3 * time.Second
)

// Hub is what the server needs of the hub.
type Hub interface {
	Webhooks(ctx context.Context) (settings workflows.Webhooks, ids []string, err error)
	WebhookKey(id string) (string, error)
	ReceiveWebhook(ctx context.Context, id string, item triggers.Item) (tasks.Task, bool, error)
}

// Server opens the port that the published configuration asks for.
type Server struct {
	hub      Hub
	dir      string
	handler  *handler
	interval time.Duration

	mu     sync.Mutex
	open   *http.Server
	served workflows.Webhooks
	ca     *authority
	failed string
}

// NewServer returns a server that keeps the certificate of the network in dir.
func NewServer(h Hub, dir string) *Server {
	return &Server{hub: h, dir: dir, handler: newHandler(h, time.Now), interval: followInterval}
}

// Run follows the published configuration until ctx ends: it opens the port
// when webhooks are turned on, moves it when they change, and closes it when
// they are turned off.
func (s *Server) Run(ctx context.Context) {
	tick := time.NewTicker(s.interval)
	defer tick.Stop()
	defer s.close()
	for {
		s.follow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) follow(ctx context.Context) {
	wanted, _, err := s.hub.Webhooks(ctx)
	if err != nil {
		// The port stays as it is: the store may answer the next time.
		return
	}
	s.mu.Lock()
	same := s.open != nil && s.served == wanted || s.open == nil && !wanted.On()
	s.mu.Unlock()
	if same {
		return
	}
	s.close()
	if !wanted.On() {
		return
	}
	err = s.listen(ctx, wanted)
	s.mu.Lock()
	defer s.mu.Unlock()
	failure := ""
	if err != nil {
		failure = err.Error()
	}
	if failure != "" && failure != s.failed {
		log.Printf("webhooks: %v", err)
	}
	s.failed = failure
}

// listen opens the port. Only the network needs other interfaces than the
// loopback, and there everything is encrypted.
func (s *Server) listen(ctx context.Context, settings workflows.Webhooks) error {
	network := settings.Reach == workflows.ReachNetwork
	var ca *authority
	if network {
		var err error
		if ca, err = loadAuthority(s.dir, time.Now()); err != nil {
			return fmt.Errorf("prepare the certificate: %w", err)
		}
	}
	host := "127.0.0.1"
	if network {
		host = ""
	}
	var config net.ListenConfig
	base, err := config.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(settings.Port)))
	if err != nil {
		return fmt.Errorf("port %d cannot be opened: %w", settings.Port, err)
	}
	var listener net.Listener = newGate(base, maxConnections)
	if network {
		listener = tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: ca.certificate})
	}
	server := &http.Server{
		Handler:           s.handler.limitedTo(settings),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      20 * time.Second,
		MaxHeaderBytes:    16 << 10,
		// What a stranger sends does not go to the log of the daemon.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	// A sender has one request to make, so its place is free at once.
	server.SetKeepAlivesEnabled(false)
	s.mu.Lock()
	s.open, s.served, s.ca = server, settings, ca
	s.mu.Unlock()
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("webhooks: %v", err)
			s.lost(server)
		}
	}()
	return nil
}

// lost forgets a server whose port failed, so the next look opens it again.
func (s *Server) lost(server *http.Server) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == server {
		s.open, s.served, s.ca = nil, workflows.Webhooks{}, nil
	}
}

func (s *Server) close() {
	s.mu.Lock()
	server := s.open
	s.open, s.served, s.ca = nil, workflows.Webhooks{}, nil
	s.mu.Unlock()
	if server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
	}
}

// Status says what the published configuration asks for and what is open.
func (s *Server) Status(ctx context.Context) (client.Webhooks, error) {
	settings, ids, err := s.hub.Webhooks(ctx)
	if err != nil {
		return client.Webhooks{}, err
	}
	s.mu.Lock()
	open, failed, ca := s.open != nil && s.served == settings, s.failed, s.ca
	s.mu.Unlock()
	if open || !settings.On() {
		failed = ""
	}
	status := client.Webhooks{Reach: settings.Reach, Port: settings.Port, Listening: open, Error: failed, Addresses: addresses(settings), Triggers: []client.WebhookTrigger{}}
	if open && ca != nil {
		status.Certificate = string(ca.pem)
	}
	slices.Sort(ids)
	for _, id := range ids {
		key, err := s.hub.WebhookKey(id)
		if err != nil {
			return client.Webhooks{}, fmt.Errorf("read the webhook key of %s: %w", id, err)
		}
		wire := client.WebhookTrigger{ID: id, Path: route + id, HasKey: key != ""}
		if last, ok := s.handler.lastRefusal(id); ok {
			wire.RefusedAt, wire.Refused = &last.at, last.reason
		}
		status.Triggers = append(status.Triggers, wire)
	}
	return status, nil
}

// addresses returns where senders find the webhooks, the likeliest first.
func addresses(settings workflows.Webhooks) []string {
	port := strconv.Itoa(settings.Port)
	switch settings.Reach {
	case workflows.ReachComputer:
		return []string{"http://127.0.0.1:" + port}
	case workflows.ReachOutside:
		return []string{settings.PublicURL, "http://127.0.0.1:" + port}
	case workflows.ReachNetwork:
		found := []string{}
		for _, address := range privateAddresses() {
			found = append(found, "https://"+net.JoinHostPort(address.String(), port))
		}
		return append(found, "https://127.0.0.1:"+port)
	default:
		return []string{}
	}
}

// privateAddresses returns the addresses of this computer in its private
// networks, IPv4 first because it is the one that people type.
func privateAddresses() []netip.Addr {
	all, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var found []netip.Addr
	for _, address := range all {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil {
			continue
		}
		if ip := prefix.Addr().Unmap(); ip.IsPrivate() {
			found = append(found, ip)
		}
	}
	slices.SortStableFunc(found, func(a, b netip.Addr) int { return cmp.Compare(a.BitLen(), b.BitLen()) })
	return found
}
