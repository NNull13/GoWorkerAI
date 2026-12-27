package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestSecretsRouteNamesTheKeys(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /secrets", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, client.SecretList{Names: []string{"mail"}})
	})
	api := client.New(client.SocketPath(stubDaemon(t, mux)))
	t.Cleanup(api.CloseIdleConnections)
	handler := NewAssetHandler(http.NotFoundHandler(), NewClientBackend(api, daemon.Outage{}), Native{})
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/secrets", http.NoBody))
	if got := strings.TrimSpace(answer.Body.String()); got != `{"names":["mail"]}` {
		t.Fatalf("GET /secrets = %s", got)
	}
}
