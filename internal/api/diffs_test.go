package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
)

func TestTaskDiffRefusesBadQueriesBeforeReading(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/tasks/t_0001/diff?snapshot=",
		"/tasks/t_0001/diff?snapshot=a&snapshot=b",
		"/tasks/t_0001/diff?path=/etc/passwd",
		"/tasks/t_0001/diff?snapshot=a&step=b",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken).ServeHTTP(response, operatorRequest(http.MethodGet, target, nil))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", response.Code, response.Body)
			}
		})
	}
}
