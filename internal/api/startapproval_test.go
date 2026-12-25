package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
)

func TestStartApprovalRoutes(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, strings.NewReader(body)))
		return response
	}
	for _, on := range []bool{true, false} {
		body := `{"on":false}`
		if on {
			body = `{"on":true}`
		}
		if got := decodeFeedJSON[client.StartApproval](t, post("/start-approval", body)); got.On != on {
			t.Fatalf("answer = %+v, want on = %v", got, on)
		}
		if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); status.StartApproval != on {
			t.Fatalf("hub = %+v, want start approval %v", status, on)
		}
	}
	for _, tt := range []struct {
		path, body string
		want       int
	}{
		{"/start-approval", `{"on":"yes"}`, http.StatusBadRequest},
		{"/tasks/t_9999/start", `{"decision":"approve"}`, http.StatusNotFound},
		{"/tasks/t_9999/start", `{"decision":"later"}`, http.StatusBadRequest},
	} {
		if response := post(tt.path, tt.body); response.Code != tt.want {
			t.Errorf("%s %s = %d %s, want %d", tt.path, tt.body, response.Code, response.Body, tt.want)
		}
	}
}
