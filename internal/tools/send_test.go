package tools

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendSaysIfTheReceiverWasReached(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(nil)
	closed.Close()
	cut := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(cut.Close)
	for _, tt := range []struct {
		name, address string
		want          bool
	}{
		{"no such server", "http://nobody.invalid", false},
		{"nobody listens", closed.URL, false},
		{"no encryption", strings.Replace(cut.URL, "http:", "https:", 1), false},
		{"cut before the answer", cut.URL, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The transport has no proxy, which would answer for the receiver.
			client := http.Client{Transport: &http.Transport{}}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tt.address, strings.NewReader("hello"))
			if err != nil {
				t.Fatal(err)
			}
			res, reached, err := Send(&client, req)
			if err == nil {
				_ = res.Body.Close()
				t.Fatalf("answer = %s, want an error", res.Status)
			}
			if reached != tt.want {
				t.Errorf("reached = %t with %v, want %t", reached, err, tt.want)
			}
		})
	}
}
