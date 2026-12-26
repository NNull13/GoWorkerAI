package agentmcp

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const fixtureAgentToken = "agent-secret-token-4f9a"

// reply is one canned daemon answer.
type reply struct {
	status int
	body   string
}

// seenRequest is what the fake daemon saw of one request.
type seenRequest struct {
	Method, URI, Auth, Body string
}

// agentDaemon is a fake daemon on a Unix socket that serves canned replies
// keyed by "METHOD /decoded/path" and records every request.
type agentDaemon struct {
	mu     sync.Mutex
	reqs   []seenRequest
	routes map[string]reply
}

func (d *agentDaemon) seen() []seenRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]seenRequest(nil), d.reqs...)
}

// newAgentDaemon starts the fake daemon and points GOWORKER_SOCKET and
// GOWORKER_AGENT_TOKEN_FILE at it. The token file holds fixtureAgentToken
// with whitespace around it, as a file written by hand might.
func newAgentDaemon(t *testing.T, routes map[string]reply) *agentDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "gwa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	tokenFile := filepath.Join(dir, "t")
	if err = os.WriteFile(tokenFile, []byte("  "+fixtureAgentToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := &agentDaemon{routes: routes}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.reqs = append(d.reqs, seenRequest{Method: r.Method, URI: r.RequestURI, Auth: r.Header.Get("Authorization"), Body: string(body)})
		d.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+fixtureAgentToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthorized","message":"bad token"}`))
			return
		}
		rep, ok := d.routes[r.Method+" "+r.URL.Path]
		if !ok {
			rep = reply{http.StatusNotFound, `{"code":"not_found","message":"no such route"}`}
		}
		if rep.status == 0 {
			rep.status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		_, _ = w.Write([]byte(rep.body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("GOWORKER_SOCKET", sock)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)
	return d
}
