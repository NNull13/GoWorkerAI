package app

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// shortDir returns a short temp directory. Unix socket paths are limited to
// about 100 bytes, which t.TempDir can exceed because it embeds the test name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// stubDaemon serves handler on a Unix socket and returns the state directory.
func stubDaemon(t *testing.T, handler http.Handler) string {
	t.Helper()
	dir := shortDir(t)
	ln, err := net.Listen("unix", client.SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return dir
}
