package eval

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestEvalRequireIdleAcceptsRejectedHistory(t *testing.T) {
	dir, err := os.MkdirTemp("", "gwev")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[{"id":"t_1","status":"rejected"},{"id":"t_2","status":"failed"}]}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock)
	defer c.CloseIdleConnections()
	if err := evalRequireIdle(t.Context(), c); err != nil {
		t.Fatalf("a rejected task must not block eval: %v", err)
	}
}
