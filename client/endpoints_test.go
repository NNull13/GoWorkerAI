package client

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type deadlineTransport func(*http.Request) (*http.Response, error)

func (f deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestEventsUsesRequestSpecificTimeout(t *testing.T) {
	check := func(path, query, response string, timeout time.Duration) deadlineTransport {
		return func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != path || r.URL.RawQuery != query {
				t.Errorf("request = %s, want %s query %q", r.URL.RequestURI(), path, query)
			}
			deadline, ok := r.Context().Deadline()
			if remaining := time.Until(deadline); !ok || remaining > timeout || remaining < timeout-time.Second {
				t.Errorf("request deadline was %s away, want approximately %s", remaining, timeout)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(response))}, nil
		}
	}
	c := &Client{http: &http.Client{Timeout: 12 * time.Second}}
	c.http.Transport = check("/events", "after=8&limit=2&task=a%2Fb&wait=30s", `{"events":[],"next":8}`, 35*time.Second)
	page, err := c.Events(t.Context(), 8, EventsOptions{Wait: 30 * time.Second, Limit: 2, Task: "a/b"})
	if err != nil || page.Next != 8 || page.Events == nil || len(page.Events) != 0 {
		t.Fatalf("events page = %+v, %v", page, err)
	}
	c.http.Transport = check("/hub", "", `{"paused":true,"active_task":null,"queued":1,"revision":"rev"}`, 12*time.Second)
	status, err := c.Hub(t.Context())
	if err != nil || !status.Paused || status.ActiveTask != nil || status.Queued != 1 || status.Revision == nil || *status.Revision != "rev" {
		t.Fatalf("hub status = %+v, %v", status, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c.http.Transport = check("/events", "after=8&wait=2m0s", `{"events":[],"next":8}`, 2*time.Second)
	if _, err := c.Events(ctx, 8, EventsOptions{Wait: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
}
