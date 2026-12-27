// Command fakegoworker stands in for the daemon in startup tests. It records
// its arguments, listens on STATE_DIR/hub.sock and answers GET /tasks.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) != 4 || os.Args[1] != "--state-dir" || os.Args[3] != "serve" {
		fmt.Fprintln(os.Stderr, "unexpected arguments:", os.Args[1:])
		os.Exit(2)
	}
	dir := os.Args[2]
	_ = os.WriteFile(filepath.Join(dir, "fake.args"), []byte(strings.Join(os.Args[1:], " ")), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "fake.pid"), []byte(fmt.Sprint(os.Getpid())), 0o600)
	ln, err := net.Listen("unix", filepath.Join(dir, "hub.sock"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[]}`))
	})
	go func() {
		time.Sleep(60 * time.Second) // safety net if a test forgets to kill it
		os.Exit(0)
	}()
	_ = http.Serve(ln, mux)
}
