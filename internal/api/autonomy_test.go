package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
)

func TestAutonomyRoutesReportInTheHubAndTheInbox(t *testing.T) {
	db := openFeedStore(t)
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	post := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, path, nil))
		return response
	}
	for _, tt := range []struct {
		path       string
		wantPaused bool
		wantReason string
	}{
		{"/autonomy/pause?reason=incident", true, "incident"},
		{"/autonomy/pause?reason=again", true, "incident"},
		{"/autonomy/resume", false, ""},
	} {
		if got := decodeFeedJSON[client.AutonomyResult](t, post(tt.path)); got.Paused != tt.wantPaused {
			t.Fatalf("%s = %+v", tt.path, got)
		}
		status := getFeedJSON[client.HubStatus](t, handler, "/hub")
		items := getFeedJSON[client.Inbox](t, handler, "/inbox").Items
		if !tt.wantPaused {
			if status.AutonomyPaused != nil || len(items) != 0 {
				t.Fatalf("%s: status = %+v, inbox = %+v", tt.path, status, items)
			}
			continue
		}
		if a := status.AutonomyPaused; a == nil || a.By != "operator" || a.Why != "incident" || status.Paused {
			t.Fatalf("%s: status = %+v", tt.path, status)
		}
		if len(items) != 1 || items[0].Kind != client.InboxAutonomyPaused || items[0].Reason != tt.wantReason {
			t.Fatalf("%s: inbox = %+v", tt.path, items)
		}
	}
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/autonomy/pause", http.NoBody))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("pause without the operator token = %d", anonymous.Code)
	}
}
