package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestWaitCommandUsage(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"no task", []string{"wait"}},
		{"only flags", []string{"wait", "--any"}},
		{"unknown condition", []string{"wait", "t_0001", "--until", "never"}},
		{"any and all", []string{"wait", "t_0001", "--any", "--all"}},
		{"negative timeout", []string{"wait", "t_0001", "--timeout", "-1s"}},
		{"bad timeout", []string{"wait", "t_0001", "--timeout", "soon"}},
		{"unknown flag", []string{"wait", "t_0001", "--bogus"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := waitCommand(t.Context(), client.New(filepath.Join(t.TempDir(), "none")), tt.args[1:])
			if got := exitCode(err); got != 2 {
				t.Fatalf("exit = %d (%v), want 2", got, err)
			}
		})
	}
}

func TestWaitCommandExitCodes(t *testing.T) {
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		status := map[string]client.TaskStatus{"t_done": client.TaskSucceeded, "t_busy": client.TaskRunning}[r.PathValue("id")]
		if status == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"no such task"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(client.Task{ID: r.PathValue("id"), Status: status})
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("task") == "t_busy" && r.URL.Query().Has("wait") {
			<-r.Context().Done()
			return
		}
		if r.URL.Query().Get("task") == "t_gone" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"no such task"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(client.EventsPage{Events: []client.Event{}})
	})
	mux.HandleFunc("GET /inbox", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(client.Inbox{}) })
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(socket)
	t.Cleanup(c.CloseIdleConnections)

	for _, tt := range []struct {
		name string
		args []string
		want int
	}{
		{"terminal", []string{"t_done"}, 0},
		{"any with one terminal", []string{"t_busy", "t_done", "--any"}, 0},
		{"timeout", []string{"t_busy", "--timeout", "30ms"}, exitWaitTimeout},
		{"unknown task", []string{"t_gone"}, 3},
		{"any with an unknown task", []string{"t_done", "t_gone", "--any"}, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := waitCommand(t.Context(), c, tt.args)
			if got := exitCode(err); got != tt.want {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.want)
			}
		})
	}

	t.Run("interrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := waitCommand(ctx, c, []string{"t_busy"})
		var exit ExitError
		if !errors.As(err, &exit) || exit.Code != 1 || exit.Message != "wait stopped" {
			t.Fatalf("waitCommand = %v, want exit 1 wait stopped", err)
		}
	})
}

func TestWaitCommandWithoutDaemon(t *testing.T) {
	t.Parallel()
	err := waitCommand(t.Context(), client.New(filepath.Join(t.TempDir(), "none")), []string{"t_0001"})
	if got := exitCode(err); got != 5 {
		t.Fatalf("exit = %d (%v), want 5", got, err)
	}
}
