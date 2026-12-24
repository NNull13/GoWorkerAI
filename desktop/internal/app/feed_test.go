package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestFeedResumesAfterDaemonRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	socket := client.SocketPath(shortDir(t))
	daemonClient := client.New(socket)
	t.Cleanup(daemonClient.CloseIdleConnections)
	var requests []string
	var mu sync.Mutex
	handler := func(events []client.Event) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			after := r.URL.Query().Get("after")
			mu.Lock()
			requests = append(requests, after)
			mu.Unlock()
			if r.URL.Query().Get("wait") != "25s" {
				t.Errorf("wait = %q", r.URL.Query().Get("wait"))
			}
			if after == "4" || (after == "2" && len(events) == 2) {
				<-r.Context().Done()
				return
			}
			reply(w, 200, client.EventsPage{Events: events, Next: events[len(events)-1].Seq})
		}
	}
	start := func(h http.Handler) *httptest.Server {
		t.Helper()
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(h)
		server.Listener = ln
		server.Start()
		t.Cleanup(server.Close)
		return server
	}
	original := start(handler([]client.Event{{Seq: 1}, {Seq: 2}}))
	feed := newLiveFeed(daemonClient)
	feed.retry = 10 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		feed.run(ctx)
	}()
	defer func() { cancel(); <-done }()
	first, err := feed.read(ctx, 0)
	if err != nil || first.Next != 2 || len(first.Events) != 2 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	// Stop accepting first: a feed that reconnects between closing the
	// connections and closing the listener would wait out a long poll on the
	// old server, past the deadline.
	_ = original.Listener.Close()
	original.CloseClientConnections()
	original.Close()
	if _, err := feed.read(ctx, 2); err == nil {
		t.Fatal("feed did not report the disconnected transport")
	}

	restarted := handler([]client.Event{{Seq: 2}, {Seq: 3}, {Seq: 4}})
	restartCursor := make(chan string, 1)
	var recordRestart sync.Once
	start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordRestart.Do(func() { restartCursor <- r.URL.Query().Get("after") })
		restarted(w, r)
	}))
	deadline := time.NewTicker(20 * time.Millisecond)
	defer deadline.Stop()
	for {
		second, err := feed.read(ctx, first.Next)
		if err == nil {
			if resumedAfter := <-restartCursor; resumedAfter != "2" {
				t.Fatalf("first cursor after restart = %q, want 2", resumedAfter)
			}
			if second.Next != 4 || len(second.Events) != 2 || second.Events[0].Seq != 3 || second.Events[1].Seq != 4 {
				t.Fatalf("restarted page = %+v", second)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("feed did not reconnect")
		case <-deadline.C:
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 || requests[0] != "0" || requests[1] != "2" {
		t.Fatalf("daemon cursors = %v", requests)
	}
}

// A window that asks right after the daemon came back must not get the error
// of the last failed try.
func TestFeedReadWaitsForTheNextTryAfterAnError(t *testing.T) {
	feed := newLiveFeed(nil)
	feed.publish(client.EventsPage{}, errors.New("connection refused"))
	type result struct {
		page client.EventsPage
		err  error
	}
	results := make(chan result, 1)
	read := func() {
		page, err := feed.read(t.Context(), 0)
		results <- result{page, err}
	}
	go read()
	select {
	case got := <-results:
		t.Fatalf("read answered with the old state: %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
	feed.publish(client.EventsPage{Events: []client.Event{{Seq: 1}}}, nil)
	if got := <-results; got.err != nil || got.page.Next != 1 {
		t.Fatalf("read after the reconnection = %+v", got)
	}
}

func TestFeedReplaysDiscardedPage(t *testing.T) {
	dir := stubDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != "0" || r.URL.Query().Has("wait") {
			t.Errorf("unexpected replay request %s", r.URL.RawQuery)
		}
		reply(w, 200, client.EventsPage{Events: []client.Event{{Seq: 1}}, Next: 1})
	}))
	feed := newLiveFeed(client.New(client.SocketPath(dir)))
	events := make([]client.Event, 2*feedPageSize+1)
	for i := range events {
		events[i].Seq = int64(i + 1)
	}
	feed.publish(client.EventsPage{Events: events}, nil)
	page, err := feed.read(t.Context(), 0)
	if err != nil || page.Next != 1 {
		t.Fatalf("durable replay = %+v, %v", page, err)
	}
	page, err = feed.read(t.Context(), 1)
	if err != nil || len(page.Events) != feedPageSize || page.Events[0].Seq != 2 || !page.More {
		t.Fatalf("buffered replay has %d events from %d, more %t, %v", len(page.Events), page.Events[0].Seq, page.More, err)
	}
	// The end of what is kept is the end only when the daemon has no more either.
	for _, more := range []bool{true, false} {
		feed.publish(client.EventsPage{More: more}, nil)
		page, err = feed.read(t.Context(), 1+feedPageSize)
		if err != nil || page.Next != 2*feedPageSize+1 || page.More != more {
			t.Fatalf("last buffered page ends at %d, more %t, %v, want more %t", page.Next, page.More, err, more)
		}
	}
}
