package cli

import (
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	var (
		mu    sync.Mutex
		seen  []recorded
		count = map[string]int{}
	)
	c := startDaemon(t, func(w http.ResponseWriter, r *http.Request) {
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
	})
	return c, func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), seen...)
	}
}

// startDaemon serves handler on a Unix socket and returns a client for it.
func startDaemon(t *testing.T, handler http.HandlerFunc) *client.Client {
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
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return client.New(socket)
}

// publishingDaemon keeps the configuration that is published to it, and the keys.
type publishingDaemon struct {
	config  json.RawMessage
	secrets map[string]string
	// trial answers the trial of a tool, and tried is the last one.
	trial canned
	tried client.TryToolRequest
}

// start serves the daemon until the test ends. Its revisions are r0, r1 and so on.
func (d *publishingDaemon) start(t *testing.T) *client.Client {
	t.Helper()
	d.secrets = map[string]string{}
	published := 0
	var mu sync.Mutex
	return startDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		revision := "r" + strconv.Itoa(published)
		reply := func(answer canned) {
			w.Header().Set("Content-Type", "application/json")
			if answer.status != 0 {
				w.WriteHeader(answer.status)
			}
			_, _ = io.WriteString(w, answer.body)
		}
		secret, isSecret := strings.CutPrefix(r.URL.Path, "/secrets/")
		switch route := r.Method + " " + r.URL.Path; {
		case route == "GET /config" && d.config == nil:
			reply(errorAnswer(http.StatusNotFound, "NOT_FOUND", "no configuration is active"))
		case route == "GET /config":
			raw, _ := json.Marshal(client.Revision{ID: revision, Data: d.config})
			reply(canned{body: string(raw)})
		case route == "POST /config/preview":
			reply(canned{body: `{"active":"` + revision + `","changes":[],"authority":[],"stops":[]}`})
		case route == "POST /config":
			var req client.PublishConfigRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || d.config == nil && req.Expected != "none" || d.config != nil && req.Expected != revision {
				reply(errorAnswer(http.StatusConflict, "REVISION_CONFLICT", "expected "+req.Expected))
				return
			}
			published++
			d.config = req.Config
			reply(canned{body: `{"id":"r` + strconv.Itoa(published) + `"}`})
		case route == "GET /tasks":
			reply(canned{body: `{"tasks":[]}`})
		case route == "GET /secrets":
			raw, _ := json.Marshal(client.SecretList{Names: slices.Sorted(maps.Keys(d.secrets))})
			reply(canned{body: string(raw)})
		case isSecret:
			var req client.SecretRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			d.secrets[secret] = req.Value
			reply(canned{body: `{"accepted":true}`})
		case route == "POST /tools/try":
			d.tried = client.TryToolRequest{}
			_ = json.NewDecoder(r.Body).Decode(&d.tried)
			reply(d.trial)
		default:
			reply(errorAnswer(http.StatusNotFound, "NOT_FOUND", "no such route"))
		}
	})
}

// typeIn puts text where a command reads what a person types.
func typeIn(t *testing.T, text string) {
	t.Helper()
	in, isTTY := promptIn, promptIsTTY
	promptIn, promptIsTTY = strings.NewReader(text), func() bool { return false }
	t.Cleanup(func() { promptIn, promptIsTTY = in, isTTY })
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
