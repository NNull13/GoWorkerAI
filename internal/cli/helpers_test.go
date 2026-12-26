package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// canned is one answer of the recording daemon.
type canned struct {
	status int // 0 means 200
	body   string
	// later answers the second and following requests to the same route; the
	// last one repeats. Empty means the route always answers the same.
	later []canned
}

// errorAnswer is the answer of a daemon that refuses a request.
func errorAnswer(status int, code, message string) canned {
	raw, err := json.Marshal(client.ErrorResponse{Code: code, Message: message})
	if err != nil {
		panic(err)
	}
	return canned{status: status, body: string(raw)}
}

// recorded is what the recording daemon saw of one request. URI keeps the
// query exactly as it was sent.
type recorded struct {
	Method, URI, Body string
}

// startRecordingDaemon serves routes on a Unix socket and returns a client for
// it and a function that lists the requests seen so far. A route is
// "METHOD /path" without the query; any other request gets a 404.
func startRecordingDaemon(t *testing.T, routes map[string]canned) (*client.Client, func() []recorded) {
	t.Helper()
	// The path of a Unix socket is limited to 104 bytes on macOS.
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	var (
		mu    sync.Mutex
		seen  []recorded
		count = map[string]int{}
	)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		route := r.Method + " " + r.URL.Path
		mu.Lock()
		seen = append(seen, recorded{Method: r.Method, URI: r.RequestURI, Body: string(body)})
		nth := count[route]
		count[route]++
		mu.Unlock()
		answer, ok := routes[route]
		switch {
		case !ok:
			answer = errorAnswer(http.StatusNotFound, "NOT_FOUND", "no such route")
		case nth > 0 && len(answer.later) > 0:
			answer = answer.later[min(nth, len(answer.later))-1]
		}
		if answer.status == 0 {
			answer.status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return client.New(socket), func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), seen...)
	}
}

// captureStderr returns what fn prints to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	func() {
		defer func() { os.Stderr = old; _ = w.Close() }()
		fn()
	}()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
