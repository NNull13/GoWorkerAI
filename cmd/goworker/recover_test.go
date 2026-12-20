package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestRecoveryCLI(t *testing.T) {
	state, err := os.MkdirTemp("", "gwr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	listener, err := net.Listen("unix", filepath.Join(state, "hub.sock"))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 10)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(client.Recovery{ProcessGroup: "unknown"})
		case r.URL.Path == "/resume":
			_ = json.NewEncoder(w).Encode(client.ResumeResult{Resumed: true})
		default:
			_ = json.NewEncoder(w).Encode(client.RecoveryResult{Accepted: true, TaskID: "t_0002"})
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	for _, action := range []string{"show", "discard", "keep", "retry"} {
		t.Run(action, func(t *testing.T) {
			stdout, _ := cliProcess(t, 0, "--state-dir", state, "recover", action, "t_0001")
			if !json.Valid([]byte(stdout)) {
				t.Fatalf("invalid JSON: %q", stdout)
			}
			method, suffix := "POST", "/"+action
			if action == "show" {
				method, suffix = "GET", ""
			}
			if got := <-seen; got != method+" /tasks/t_0001/recovery"+suffix {
				t.Fatalf("request = %q", got)
			}
		})
	}
	_, _ = cliProcess(t, 0, "--state-dir", state, "resume", "--force")
	if got := <-seen; got != "POST /resume?force=true" {
		t.Fatalf("force request = %q", got)
	}
	for _, args := range [][]string{{"recover"}, {"recover", "show"}, {"recover", "other", "t_1"}, {"recover", "keep", "t_1", "extra"}, {"resume", "--force", "extra"}} {
		_, stderr := cliProcess(t, 2, append([]string{"--state-dir", state}, args...)...)
		if !strings.Contains(stderr, "usage") && !strings.Contains(stderr, "invalid arguments") {
			t.Fatalf("stderr = %q", stderr)
		}
	}
}
