package app

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const feedWait = 25 * time.Second
const feedPageSize = 200

type liveFeed struct {
	api                     *client.Client
	mu                      sync.Mutex
	changed                 chan struct{}
	events                  []client.Event
	after, discardedThrough int64
	err                     error
	// observe sees every page the loop reads, before the next read. Set it before run.
	observe func(context.Context, []client.Event)
	// firstRetry is the wait after the first failed read; it doubles up to
	// nextBackoff's bound. Set it before run.
	firstRetry time.Duration
}

func newLiveFeed(api *client.Client) *liveFeed {
	return &liveFeed{api: api, changed: make(chan struct{}), firstRetry: time.Second}
}

func nextBackoff(delay time.Duration) time.Duration {
	return min(2*delay, 10*time.Second)
}

func (f *liveFeed) run(ctx context.Context) {
	delay := f.firstRetry
	var lastSeq int64
	for ctx.Err() == nil {
		page, err := f.api.Events(ctx, lastSeq, client.EventsOptions{Wait: feedWait, Limit: feedPageSize})
		if ctx.Err() != nil {
			return
		}
		lastSeq = f.publish(page.Events, err)
		if err == nil {
			if f.observe != nil {
				f.observe(ctx, page.Events)
			}
			delay = f.firstRetry
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			delay = nextBackoff(delay)
		}
	}
}

func (f *liveFeed) publish(events []client.Event, err error) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	wasOffline := f.err != nil
	f.err = err
	for _, event := range events {
		if event.Seq > f.after {
			f.events = append(f.events, event)
			f.after = event.Seq
		}
	}
	if n := len(f.events) - 2*feedPageSize; n > 0 {
		f.discardedThrough = f.events[n-1].Seq
		f.events = slices.Clone(f.events[n:])
	}
	if len(events) > 0 || err != nil || wasOffline {
		close(f.changed)
		f.changed = make(chan struct{})
	}
	return f.after
}

func (f *liveFeed) read(parent context.Context, after int64) (client.EventsPage, error) {
	ctx, cancel := context.WithTimeout(parent, feedWait)
	defer cancel()
	for {
		f.mu.Lock()
		if after < f.discardedThrough {
			// A slow or newly opened view can replay history from the durable feed.
			f.mu.Unlock()
			return f.api.Events(ctx, after, client.EventsOptions{Limit: feedPageSize})
		}
		i := sort.Search(len(f.events), func(i int) bool { return f.events[i].Seq > after })
		events := slices.Clone(f.events[i:min(i+feedPageSize, len(f.events))])
		changed, err := f.changed, f.err
		f.mu.Unlock()
		if len(events) > 0 {
			return client.EventsPage{Events: events, Next: events[len(events)-1].Seq}, nil
		}
		if err != nil {
			return client.EventsPage{}, err
		}
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return client.EventsPage{}, err
			}
			return client.EventsPage{Events: []client.Event{}, Next: after}, nil
		case <-changed:
		}
	}
}
