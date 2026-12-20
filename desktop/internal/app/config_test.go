package app

import (
	"context"
	"github.com/NNull13/GoWorkerAI/client"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type configBackend struct {
	backend
	view    configView
	err     error
	request client.PublishConfigRequest
}

func (b *configBackend) Config(context.Context) (configView, error) { return b.view, b.err }
func (b *configBackend) PublishConfig(_ context.Context, r client.PublishConfigRequest) (configView, error) {
	b.request = r
	return b.view, b.err
}
func TestConfigRoutes(t *testing.T) {
	b := &configBackend{}
	h := NewAssetHandler(http.NotFoundHandler(), b, nil)
	cases := []struct {
		method, body string
		status       int
		code         string
	}{{"GET", "", 200, `"config":null`}, {"POST", `{"expected":"none","config":{},"confirm":true}`, 200, ""}, {"POST", `{"config":{},"extra":1}`, 400, "BAD_REQUEST"}, {"POST", `{"config":{}} {}`, 400, "BAD_REQUEST"}, {"POST", `{"config":null}`, 400, "BAD_REQUEST"}, {"POST", `{"config":{"x":"` + strings.Repeat("x", client.MaxPublishConfigBytes) + `"}}`, 413, "TOO_LARGE"}, {"PUT", "", 405, ""}}
	for _, c := range cases {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, "/config", strings.NewReader(c.body)))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.code) {
			t.Fatalf("%s: %d %s", c.method, w.Code, w.Body.String())
		}
		if c.status == 405 && w.Header().Get("Allow") != "GET, POST" {
			t.Fatal(w.Header())
		}
	}
	if !b.request.Confirm {
		t.Fatal("confirm lost")
	}
	for _, e := range []*apiError{{status: 409, Code: "AUTHORITY_CONFIRMATION", Changes: []string{"profile/a"}}, {status: 409, Code: "REVISION_CONFLICT"}, {status: 400, Code: "CONFIG_INVALID", Path: "agents.x"}} {
		b.err = e
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/config", strings.NewReader(`{"config":{}}`)))
		if w.Code != e.status || !strings.Contains(w.Body.String(), e.Code) || !strings.Contains(w.Body.String(), e.Path) || (len(e.Changes) > 0 && !strings.Contains(w.Body.String(), e.Changes[0])) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestMapAuthorityChanges(t *testing.T) {
	b := &clientBackend{}
	err := b.mapError(&client.APIError{StatusCode: 409, Code: "AUTHORITY_CONFIRMATION", Changes: []string{"profile/a"}})
	got := err.(*apiError)
	if len(got.Changes) != 1 || got.Changes[0] != "profile/a" {
		t.Fatalf("changes: %v", got.Changes)
	}
}
